package usecase

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	liveAvatarFirstPCMChunk = 28800 // 600 ms of 24 kHz, mono, signed 16-bit PCM.
	liveAvatarPCMChunk      = 48000 // 1 second of 24 kHz, mono, signed 16-bit PCM.
	liveAvatarMaxWSMessage  = 1 << 20
)

type LiveAvatarTransportEvent struct {
	TenantID        string
	SessionID       string
	Type            string
	ConnectionState string
	OccurredAt      time.Time
}

type LiveAvatarTransportObserver interface {
	OnLiveAvatarTransportEvent(context.Context, LiveAvatarTransportEvent)
}

type NoopLiveAvatarTransportObserver struct{}

func (NoopLiveAvatarTransportObserver) OnLiveAvatarTransportEvent(context.Context, LiveAvatarTransportEvent) {
}

type LiveAvatarTransportRef struct {
	SessionID       string
	TenantID        string
	StreamSessionID string
}

type LiveAvatarTransportStart struct {
	WebSocketURL       string
	LiveKitURL         string
	LiveKitClientToken string
	MaxDurationSeconds int
}

type LiveAvatarTransportManager interface {
	Connect(ctx context.Context, ref LiveAvatarTransportRef, start LiveAvatarTransportStart) error
	Media(tenantID, streamSessionID string) (*domain.LiveAvatarMediaToken, error)
	Speak(ctx context.Context, tenantID, streamSessionID string, pcm []byte) (string, error)
	Command(ctx context.Context, tenantID, streamSessionID, eventType string) (string, error)
	Close(tenantID, streamSessionID string) error
	CloseAll()
}

type LiveAvatarSocketManagerOptions struct {
	Dialer              *websocket.Dialer
	ConnectTimeout      time.Duration
	KeepAliveInterval   time.Duration
	AllowedHostSuffixes []string
	AllowInsecureLocal  bool
	Observer            LiveAvatarTransportObserver
	Logger              *slog.Logger
}

type liveAvatarSocketManager struct {
	dialer              *websocket.Dialer
	connectTimeout      time.Duration
	keepAliveInterval   time.Duration
	allowedHostSuffixes []string
	allowInsecureLocal  bool
	observer            LiveAvatarTransportObserver
	logger              *slog.Logger
	mu                  sync.RWMutex
	transports          map[string]*liveAvatarSocketTransport
}

type liveAvatarSocketTransport struct {
	ref           LiveAvatarTransportRef
	conn          *websocket.Conn
	media         domain.LiveAvatarMediaToken
	writeMu       sync.Mutex
	closeOnce     sync.Once
	cancel        context.CancelFunc
	connected     chan struct{}
	connectedOnce sync.Once
	stateMu       sync.RWMutex
	state         string
}

func NewLiveAvatarSocketManager(opts LiveAvatarSocketManagerOptions) LiveAvatarTransportManager {
	dialer := opts.Dialer
	if dialer == nil {
		copyDialer := *websocket.DefaultDialer
		dialer = &copyDialer
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = 20 * time.Second
	}
	if opts.KeepAliveInterval <= 0 {
		opts.KeepAliveInterval = 2 * time.Minute
	}
	if len(opts.AllowedHostSuffixes) == 0 {
		opts.AllowedHostSuffixes = []string{".liveavatar.com", ".livekit.cloud"}
	}
	if opts.Observer == nil {
		opts.Observer = NoopLiveAvatarTransportObserver{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &liveAvatarSocketManager{
		dialer:              dialer,
		connectTimeout:      opts.ConnectTimeout,
		keepAliveInterval:   opts.KeepAliveInterval,
		allowedHostSuffixes: normalizeHostSuffixes(opts.AllowedHostSuffixes),
		allowInsecureLocal:  opts.AllowInsecureLocal,
		observer:            opts.Observer,
		logger:              opts.Logger,
		transports:          make(map[string]*liveAvatarSocketTransport),
	}
}

func (m *liveAvatarSocketManager) Connect(
	ctx context.Context,
	ref LiveAvatarTransportRef,
	start LiveAvatarTransportStart,
) error {
	if strings.TrimSpace(ref.SessionID) == "" || strings.TrimSpace(ref.TenantID) == "" ||
		strings.TrimSpace(ref.StreamSessionID) == "" {
		return fmt.Errorf("%w: transport reference is incomplete", domain.ErrValidation)
	}
	if err := m.validateWebSocketURL(start.WebSocketURL); err != nil {
		return err
	}
	connectCtx, cancel := context.WithTimeout(ctx, m.connectTimeout)
	defer cancel()
	conn, _, err := m.dialer.DialContext(connectCtx, start.WebSocketURL, nil)
	if err != nil {
		return fmt.Errorf("connect LiveAvatar WebSocket: %w", err)
	}
	conn.SetReadLimit(liveAvatarMaxWSMessage)
	runCtx, runCancel := context.WithCancel(context.Background())
	transport := &liveAvatarSocketTransport{
		ref:  ref,
		conn: conn,
		media: domain.LiveAvatarMediaToken{
			LiveKitURL: strings.TrimSpace(start.LiveKitURL),
			Token:      strings.TrimSpace(start.LiveKitClientToken),
			ExpiresIn:  start.MaxDurationSeconds,
		},
		cancel:    runCancel,
		connected: make(chan struct{}),
		state:     domain.LiveAvatarConnectionConnecting,
	}
	m.mu.Lock()
	if existing := m.transports[ref.SessionID]; existing != nil {
		m.mu.Unlock()
		runCancel()
		_ = conn.Close()
		return domain.ErrLiveAvatarSessionConflict
	}
	m.transports[ref.SessionID] = transport
	m.mu.Unlock()

	go m.readLoop(runCtx, transport)
	go m.keepAliveLoop(runCtx, transport)
	select {
	case <-transport.connected:
		return nil
	case <-connectCtx.Done():
		_ = m.closeTransport(transport)
		m.remove(ref.SessionID)
		return fmt.Errorf("wait for LiveAvatar connected state: %w", connectCtx.Err())
	}
}

func (m *liveAvatarSocketManager) Media(tenantID, streamSessionID string) (*domain.LiveAvatarMediaToken, error) {
	transport := m.find(tenantID, streamSessionID)
	if transport == nil {
		return nil, domain.ErrLiveAvatarTransportMissing
	}
	transport.stateMu.RLock()
	state := transport.state
	transport.stateMu.RUnlock()
	if state != domain.LiveAvatarConnectionConnected {
		return nil, domain.ErrLiveAvatarTransportMissing
	}
	media := transport.media
	return &media, nil
}

func (m *liveAvatarSocketManager) Speak(
	ctx context.Context,
	tenantID, streamSessionID string,
	pcm []byte,
) (string, error) {
	transport := m.find(tenantID, streamSessionID)
	if transport == nil {
		return "", domain.ErrLiveAvatarTransportMissing
	}
	if len(pcm) == 0 || len(pcm)%2 != 0 {
		return "", domain.ErrLiveAvatarAudioFormat
	}
	eventID := "speak-" + uuid.NewString()
	offset := 0
	chunkSize := liveAvatarFirstPCMChunk
	for offset < len(pcm) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		end := offset + chunkSize
		if end > len(pcm) {
			end = len(pcm)
		}
		if err := m.writeJSON(transport, map[string]any{
			"type":     "agent.speak",
			"event_id": eventID,
			"audio":    base64.StdEncoding.EncodeToString(pcm[offset:end]),
		}); err != nil {
			return "", err
		}
		offset = end
		chunkSize = liveAvatarPCMChunk
	}
	if err := m.writeJSON(transport, map[string]any{
		"type":     "agent.speak_end",
		"event_id": eventID,
	}); err != nil {
		return "", err
	}
	return eventID, nil
}

func (m *liveAvatarSocketManager) Command(
	ctx context.Context,
	tenantID, streamSessionID, eventType string,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch eventType {
	case "agent.interrupt", "agent.start_listening", "agent.stop_listening":
	default:
		return "", fmt.Errorf("%w: unsupported LiveAvatar command", domain.ErrValidation)
	}
	transport := m.find(tenantID, streamSessionID)
	if transport == nil {
		return "", domain.ErrLiveAvatarTransportMissing
	}
	eventID := strings.ReplaceAll(eventType, ".", "-") + "-" + uuid.NewString()
	if err := m.writeJSON(transport, map[string]any{
		"type":     eventType,
		"event_id": eventID,
	}); err != nil {
		return "", err
	}
	return eventID, nil
}

func (m *liveAvatarSocketManager) Close(tenantID, streamSessionID string) error {
	transport := m.find(tenantID, streamSessionID)
	if transport == nil {
		return nil
	}
	m.remove(transport.ref.SessionID)
	return m.closeTransport(transport)
}

func (m *liveAvatarSocketManager) CloseAll() {
	m.mu.Lock()
	transports := make([]*liveAvatarSocketTransport, 0, len(m.transports))
	for _, transport := range m.transports {
		transports = append(transports, transport)
	}
	m.transports = make(map[string]*liveAvatarSocketTransport)
	m.mu.Unlock()
	for _, transport := range transports {
		_ = m.closeTransport(transport)
	}
}

func (m *liveAvatarSocketManager) readLoop(ctx context.Context, transport *liveAvatarSocketTransport) {
	defer func() {
		transport.stateMu.RLock()
		state := transport.state
		transport.stateMu.RUnlock()
		if state != domain.LiveAvatarConnectionClosing && state != domain.LiveAvatarConnectionClosed {
			m.publish(transport.ref, "transport.disconnected", domain.LiveAvatarConnectionFailed)
		}
	}()
	for {
		_, payload, err := transport.conn.ReadMessage()
		if err != nil {
			if ctx.Err() == nil {
				m.logger.Warn("LiveAvatar WebSocket disconnected",
					"session_id", transport.ref.SessionID,
					"error", err,
				)
			}
			return
		}
		var event struct {
			Type  string `json:"type"`
			State string `json:"state"`
			Data  struct {
				State string `json:"state"`
			} `json:"data"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			continue
		}
		eventType := strings.TrimSpace(event.Type)
		state := strings.TrimSpace(event.State)
		if state == "" {
			state = strings.TrimSpace(event.Data.State)
		}
		connectionState := ""
		if eventType == "session.state_updated" {
			connectionState = normalizeLiveAvatarConnectionState(state)
			if connectionState != "" {
				transport.stateMu.Lock()
				transport.state = connectionState
				transport.stateMu.Unlock()
			}
			if connectionState == domain.LiveAvatarConnectionConnected {
				transport.connectedOnce.Do(func() { close(transport.connected) })
			}
		}
		m.publish(transport.ref, eventType, connectionState)
		if connectionState == domain.LiveAvatarConnectionClosed ||
			connectionState == domain.LiveAvatarConnectionFailed {
			m.remove(transport.ref.SessionID)
			transport.cancel()
			return
		}
	}
}

func (m *liveAvatarSocketManager) keepAliveLoop(ctx context.Context, transport *liveAvatarSocketTransport) {
	ticker := time.NewTicker(m.keepAliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.writeJSON(transport, map[string]any{
				"type":     "session.keep_alive",
				"event_id": "keepalive-" + uuid.NewString(),
			}); err != nil {
				return
			}
		}
	}
}

func (m *liveAvatarSocketManager) writeJSON(transport *liveAvatarSocketTransport, payload any) error {
	transport.stateMu.RLock()
	state := transport.state
	transport.stateMu.RUnlock()
	if state != domain.LiveAvatarConnectionConnected {
		return domain.ErrLiveAvatarTransportMissing
	}
	transport.writeMu.Lock()
	defer transport.writeMu.Unlock()
	if err := transport.conn.WriteJSON(payload); err != nil {
		return fmt.Errorf("write LiveAvatar WebSocket command: %w", err)
	}
	return nil
}

func (m *liveAvatarSocketManager) closeTransport(transport *liveAvatarSocketTransport) error {
	var closeErr error
	transport.closeOnce.Do(func() {
		transport.stateMu.Lock()
		transport.state = domain.LiveAvatarConnectionClosing
		transport.stateMu.Unlock()
		transport.cancel()
		transport.writeMu.Lock()
		_ = transport.conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "Livento session closed"),
			time.Now().Add(time.Second),
		)
		closeErr = transport.conn.Close()
		transport.writeMu.Unlock()
		transport.stateMu.Lock()
		transport.state = domain.LiveAvatarConnectionClosed
		transport.stateMu.Unlock()
	})
	return closeErr
}

func (m *liveAvatarSocketManager) find(tenantID, streamSessionID string) *liveAvatarSocketTransport {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, transport := range m.transports {
		if transport.ref.TenantID == strings.TrimSpace(tenantID) &&
			transport.ref.StreamSessionID == strings.TrimSpace(streamSessionID) {
			return transport
		}
	}
	return nil
}

func (m *liveAvatarSocketManager) remove(sessionID string) {
	m.mu.Lock()
	delete(m.transports, sessionID)
	m.mu.Unlock()
}

func (m *liveAvatarSocketManager) publish(ref LiveAvatarTransportRef, eventType, connectionState string) {
	if eventType == "" {
		return
	}
	m.observer.OnLiveAvatarTransportEvent(context.Background(), LiveAvatarTransportEvent{
		TenantID:        ref.TenantID,
		SessionID:       ref.SessionID,
		Type:            eventType,
		ConnectionState: connectionState,
		OccurredAt:      time.Now().UTC(),
	})
}

func (m *liveAvatarSocketManager) validateWebSocketURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("%w: invalid LiveAvatar WebSocket URL", domain.ErrLiveAvatarNotConfigured)
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Scheme == "ws" && !(m.allowInsecureLocal && isLoopbackHost(host)) {
		return fmt.Errorf("%w: LiveAvatar WebSocket requires WSS", domain.ErrLiveAvatarNotConfigured)
	}
	if parsed.Scheme != "wss" && parsed.Scheme != "ws" {
		return fmt.Errorf("%w: invalid LiveAvatar WebSocket scheme", domain.ErrLiveAvatarNotConfigured)
	}
	if m.allowInsecureLocal && isLoopbackHost(host) {
		return nil
	}
	for _, suffix := range m.allowedHostSuffixes {
		if strings.HasSuffix(host, suffix) || host == strings.TrimPrefix(suffix, ".") {
			return nil
		}
	}
	return fmt.Errorf("%w: LiveAvatar WebSocket host is not allowlisted", domain.ErrLiveAvatarNotConfigured)
}

func normalizeHostSuffixes(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		if !strings.HasPrefix(value, ".") {
			value = "." + value
		}
		result = append(result, value)
	}
	return result
}

func normalizeLiveAvatarConnectionState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "connecting":
		return domain.LiveAvatarConnectionConnecting
	case "connected":
		return domain.LiveAvatarConnectionConnected
	case "closing":
		return domain.LiveAvatarConnectionClosing
	case "closed":
		return domain.LiveAvatarConnectionClosed
	case "failed":
		return domain.LiveAvatarConnectionFailed
	default:
		return ""
	}
}
