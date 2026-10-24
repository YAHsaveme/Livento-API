package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
)

const TopicAIRuntimeControlEvent = "ai.runtime.control.event"

type AIRuntimeEventPublisher interface {
	Publish(ctx context.Context, topic string, event eventbus.Event) error
}

// ScriptCompleteCommander ends a live whose AI host spoke its closing (RequestScriptCompleteEnd).
type ScriptCompleteCommander interface {
	RequestScriptCompleteEnd(ctx context.Context, tenantID, streamSessionID string) (executioncontract.CommandOutcome, bool, error)
}

const (
	scriptCompleteGrace    = 8 * time.Second // the closing audio is out; let the avatar finish the last words
	scriptCompleteRetry    = 10 * time.Second
	scriptCompleteAttempts = 4
	scriptCompleteTimeout  = 30 * time.Second
)

// isScriptCompleteEvent reports the Runtime's "the closing unit was spoken" event.
func isScriptCompleteEvent(event map[string]any) bool {
	kind, _ := event["type"].(string)
	action, _ := event["action"].(string)
	state, _ := event["state"].(string)
	return kind == "coordinator.speak_finished" && action == "close" && state == "completed"
}

// liveFollowEventInScope guards the relay: a live_follow.* event is published under the tenant/session the bridge was
// started for, so one whose own envelope names another tenant, business session, runtime session or generation must
// not reach that session's Studio. Null/absent envelope fields (non-P0 session) are scoped by the bridge alone. Other
// event types are not touched; the event itself is relayed unchanged.
func liveFollowEventInScope(session *domain.AIRuntimeSession, event map[string]any) bool {
	kind, _ := event["type"].(string)
	if !strings.HasPrefix(kind, "live_follow.") {
		return true
	}
	generation, _ := session.Metadata["execution_generation"].(string)
	for field, want := range map[string]string{
		"tenant_id":           session.TenantID,
		"business_session_id": session.StreamSessionID,
		"runtime_session_id":  session.RuntimeSessionID,
		"generation":          generation,
	} {
		raw, present := event[field]
		if raw == nil || !present {
			continue
		}
		got, isString := raw.(string)
		if !isString || (want != "" && got != want) {
			return false
		}
	}
	return true
}

type RuntimeControlEventBridgeOptions struct {
	BaseURL        string
	ViewerToken    string
	RetryMin       time.Duration
	RetryMax       time.Duration
	PublishTimeout time.Duration
	Dialer         *websocket.Dialer
	Logger         *slog.Logger
}

// RuntimeControlEventBridge keeps provider WebSockets server-side and relays
// their events into Livento's canonical event bus. The browser consumes the
// authenticated Livento SSE gateway and never receives the provider token.
type RuntimeControlEventBridge struct {
	rootCtx        context.Context
	baseURL        string
	viewerToken    string
	publisher      AIRuntimeEventPublisher
	retryMin       time.Duration
	retryMax       time.Duration
	publishTimeout time.Duration
	dialer         *websocket.Dialer
	logger         *slog.Logger

	mu       sync.Mutex
	sessions map[string]runtimeBridgeEntry
	wg       sync.WaitGroup

	workCtx     context.Context
	workCancel  context.CancelFunc
	scriptEnd   ScriptCompleteCommander
	scriptGrace time.Duration
	scriptRetry time.Duration
	ended       map[string]bool // stream sessions whose end after the closing was already scheduled
}

type runtimeBridgeEntry struct {
	id     string
	cancel context.CancelFunc
}

func NewRuntimeControlEventBridge(
	rootCtx context.Context,
	publisher AIRuntimeEventPublisher,
	opts RuntimeControlEventBridgeOptions,
) *RuntimeControlEventBridge {
	if rootCtx == nil {
		rootCtx = context.Background()
	}
	if opts.RetryMin <= 0 {
		opts.RetryMin = time.Second
	}
	if opts.RetryMax < opts.RetryMin {
		opts.RetryMax = 30 * time.Second
	}
	if opts.PublishTimeout <= 0 {
		opts.PublishTimeout = 5 * time.Second
	}
	if opts.Dialer == nil {
		copyDialer := *websocket.DefaultDialer
		copyDialer.HandshakeTimeout = 10 * time.Second
		opts.Dialer = &copyDialer
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	workCtx, workCancel := context.WithCancel(rootCtx)
	return &RuntimeControlEventBridge{
		rootCtx:        rootCtx,
		workCtx:        workCtx,
		workCancel:     workCancel,
		baseURL:        strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"),
		viewerToken:    strings.TrimSpace(opts.ViewerToken),
		publisher:      publisher,
		retryMin:       opts.RetryMin,
		retryMax:       opts.RetryMax,
		publishTimeout: opts.PublishTimeout,
		dialer:         opts.Dialer,
		logger:         opts.Logger,
		sessions:       make(map[string]runtimeBridgeEntry),
		ended:          make(map[string]bool),
		scriptGrace:    scriptCompleteGrace,
		scriptRetry:    scriptCompleteRetry,
	}
}

// EndOnScriptComplete turns the automatic end after the closing unit on. Without it the bridge
// only relays events (the default).
func (b *RuntimeControlEventBridge) EndOnScriptComplete(commander ScriptCompleteCommander) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.scriptEnd = commander
	b.mu.Unlock()
}

func (b *RuntimeControlEventBridge) scriptCompleted(session *domain.AIRuntimeSession) {
	b.mu.Lock()
	commander, grace, retry := b.scriptEnd, b.scriptGrace, b.scriptRetry
	if commander == nil || b.ended[session.StreamSessionID] {
		b.mu.Unlock()
		return
	}
	b.ended[session.StreamSessionID] = true
	b.wg.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.wg.Done()
		b.logger.Info("AI host spoke its closing; ending the live",
			"tenant_id", session.TenantID, "stream_session_id", session.StreamSessionID, "after", grace.String())
		wait := grace
		for attempt := 1; attempt <= scriptCompleteAttempts; attempt++ {
			timer := time.NewTimer(wait)
			select {
			case <-b.workCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			ctx, cancel := context.WithTimeout(b.workCtx, scriptCompleteTimeout)
			outcome, replayed, err := commander.RequestScriptCompleteEnd(ctx, session.TenantID, session.StreamSessionID)
			cancel()
			if err == nil {
				if outcome.Status == "applied" {
					b.logger.Info("live ended after the closing",
						"stream_session_id", session.StreamSessionID, "replayed", replayed)
				} else {
					b.logger.Warn("the Runtime did not apply the end after the closing",
						"stream_session_id", session.StreamSessionID, "status", outcome.Status, "reason", outcome.ReasonCode)
				}
				return
			}
			b.logger.Warn("ending the live after the closing failed",
				"stream_session_id", session.StreamSessionID, "attempt", attempt, "error", err)
			wait = retry
		}
		// Every attempt failed (Runtime or network outage): a later closing event may try again.
		b.mu.Lock()
		delete(b.ended, session.StreamSessionID)
		b.mu.Unlock()
	}()
}

func (b *RuntimeControlEventBridge) Start(session *domain.AIRuntimeSession) {
	if b == nil || session == nil || session.RuntimeSessionID == "" || b.publisher == nil || b.baseURL == "" {
		return
	}
	b.mu.Lock()
	if existing := b.sessions[session.StreamSessionID]; existing.cancel != nil {
		existing.cancel()
	}
	ctx, cancel := context.WithCancel(b.rootCtx)
	bridgeID := uuid.NewString()
	b.sessions[session.StreamSessionID] = runtimeBridgeEntry{id: bridgeID, cancel: cancel}
	b.wg.Add(1)
	b.mu.Unlock()

	sessionCopy := *session
	go func() {
		defer b.wg.Done()
		defer b.remove(sessionCopy.StreamSessionID, bridgeID)
		b.run(ctx, &sessionCopy)
	}()
}

func (b *RuntimeControlEventBridge) Stop(streamSessionID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	entry := b.sessions[strings.TrimSpace(streamSessionID)]
	delete(b.sessions, strings.TrimSpace(streamSessionID))
	b.mu.Unlock()
	if entry.cancel != nil {
		entry.cancel()
	}
}

func (b *RuntimeControlEventBridge) Resume(sessions []*domain.AIRuntimeSession) {
	for _, session := range sessions {
		b.Start(session)
	}
}

func (b *RuntimeControlEventBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(b.sessions))
	for _, entry := range b.sessions {
		cancels = append(cancels, entry.cancel)
	}
	b.sessions = make(map[string]runtimeBridgeEntry)
	b.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	b.workCancel()
	b.wg.Wait()
}

func (b *RuntimeControlEventBridge) run(ctx context.Context, session *domain.AIRuntimeSession) {
	backoff := b.retryMin
	for ctx.Err() == nil {
		err := b.consume(ctx, session)
		if ctx.Err() != nil {
			return
		}
		b.logger.Warn("AI runtime control event connection closed; retrying",
			"tenant_id", session.TenantID,
			"stream_session_id", session.StreamSessionID,
			"retry_in", backoff.String(),
			"error", err,
		)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > b.retryMax {
			backoff = b.retryMax
		}
	}
}

func (b *RuntimeControlEventBridge) consume(ctx context.Context, session *domain.AIRuntimeSession) error {
	endpoint, err := b.controlWebSocketURL(session.RuntimeSessionID)
	if err != nil {
		return err
	}
	conn, response, err := b.dialer.DialContext(ctx, endpoint, http.Header{
		"User-Agent": []string{"livento-ai-connector/1.0"},
	})
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("connect AI runtime control websocket: %w", err)
	}
	defer conn.Close()

	closeOnCancel := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-closeOnCancel:
		}
	}()
	defer close(closeOnCancel)

	for {
		var providerEvent map[string]any
		if err := conn.ReadJSON(&providerEvent); err != nil {
			return fmt.Errorf("read AI runtime control event: %w", err)
		}
		if isScriptCompleteEvent(providerEvent) {
			b.scriptCompleted(session)
		}
		if !liveFollowEventInScope(session, providerEvent) {
			b.logger.Warn("dropped a live-follow event that does not belong to this session",
				"tenant_id", session.TenantID,
				"stream_session_id", session.StreamSessionID,
			)
			continue
		}
		if err := b.publish(ctx, session, providerEvent); err != nil {
			b.logger.Error("failed to publish AI runtime control event",
				"tenant_id", session.TenantID,
				"stream_session_id", session.StreamSessionID,
				"error", err,
			)
		}
	}
}

func (b *RuntimeControlEventBridge) publish(ctx context.Context, session *domain.AIRuntimeSession, providerEvent map[string]any) error {
	eventType := normalizeRuntimeEventType(providerEvent)
	payload := map[string]any{
		"ai_session_id": session.RuntimeSessionID,
		"event":         providerEvent,
	}
	publishCtx, cancel := context.WithTimeout(ctx, b.publishTimeout)
	defer cancel()
	return b.publisher.Publish(publishCtx, TopicAIRuntimeControlEvent, eventbus.Event{
		EventID:       uuid.NewString(),
		EventType:     eventType,
		EventVersion:  "1.0",
		TenantID:      session.TenantID,
		SessionID:     session.StreamSessionID,
		CorrelationID: session.RuntimeSessionID,
		OccurredAt:    time.Now().UTC(),
		Payload:       payload,
	})
}

func (b *RuntimeControlEventBridge) controlWebSocketURL(runtimeSessionID string) (string, error) {
	base, err := url.Parse(normalizeAIRuntimeBaseURL(b.baseURL))
	if err != nil {
		return "", fmt.Errorf("parse AI runtime base URL: %w", err)
	}
	switch strings.ToLower(base.Scheme) {
	case "http":
		base.Scheme = "ws"
	case "https":
		base.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("AI runtime base URL must use http, https, ws, or wss")
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/api/v1/ws/control/" + url.PathEscape(strings.TrimSpace(runtimeSessionID))
	query := base.Query()
	if b.viewerToken != "" {
		query.Set("token", b.viewerToken)
	}
	base.RawQuery = query.Encode()
	return base.String(), nil
}

func (b *RuntimeControlEventBridge) remove(streamSessionID, bridgeID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if current := b.sessions[streamSessionID]; current.id == bridgeID {
		delete(b.sessions, streamSessionID)
	}
}

func normalizeRuntimeEventType(event map[string]any) string {
	raw, _ := event["type"].(string)
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return "ai.runtime.event"
	}
	var normalized strings.Builder
	for _, char := range raw {
		switch {
		case char >= 'a' && char <= 'z':
			normalized.WriteRune(char)
		case char >= '0' && char <= '9':
			normalized.WriteRune(char)
		case char == '.', char == '-', char == '_':
			normalized.WriteRune(char)
		default:
			normalized.WriteByte('-')
		}
	}
	return "ai.runtime." + strings.Trim(normalized.String(), ".-_")
}
