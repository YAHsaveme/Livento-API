package httpdelivery

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// SSEEvent represents a single Server-Sent Event payload.
type SSEEvent struct {
	ID        string    `json:"id,omitempty"`
	Type      string    `json:"type"`
	Data      any       `json:"data"`
	CreatedAt time.Time `json:"created_at"`
}

type SSEReplay struct {
	Events          []SSEEvent
	LastEventID     string
	GapDetected     bool
	OldestEventID   string
	NewestEventID   string
	AvailableEvents int
	ReplayedEvents  int
}

// SSEBroker manages publisher/subscriber streams for Server-Sent Events.
// It allows fan-out of events to all connected clients for a specific session.
type SSEBroker struct {
	// clients maps tenant/session stream keys -> set of client channels.
	clients     map[string]map[chan SSEEvent]bool
	replay      map[string][]SSEEvent
	mu          sync.RWMutex
	sequence    atomic.Uint64
	replayLimit int
	logger      *slog.Logger
}

// NewSSEBroker creates a new broker.
func NewSSEBroker(logger *slog.Logger) *SSEBroker {
	if logger == nil {
		logger = slog.Default()
	}
	return &SSEBroker{
		clients:     make(map[string]map[chan SSEEvent]bool),
		replay:      make(map[string][]SSEEvent),
		replayLimit: 512,
		logger:      logger,
	}
}

// Subscribe returns a channel that will receive events for the given tenant session.
// The caller MUST call Unsubscribe when the connection closes.
func (b *SSEBroker) Subscribe(tenantID, sessionID, lastEventID string) (chan SSEEvent, SSEReplay) {
	ch := make(chan SSEEvent, 100) // Buffer to prevent blocking
	key := sseStreamKey(tenantID, sessionID)

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.clients[key] == nil {
		b.clients[key] = make(map[chan SSEEvent]bool)
	}
	b.clients[key][ch] = true
	replay := b.replayLocked(key, lastEventID)

	b.logger.Debug(
		"client subscribed to SSE",
		"tenant_id", tenantID,
		"session_id", sessionID,
		"last_event_id", lastEventID,
		"replay_count", replay.ReplayedEvents,
		"gap_detected", replay.GapDetected,
		"total_subscribers", len(b.clients[key]),
	)
	return ch, replay
}

// Unsubscribe removes a client channel from the session's broadcast list and closes it.
func (b *SSEBroker) Unsubscribe(tenantID, sessionID string, ch chan SSEEvent) {
	key := sseStreamKey(tenantID, sessionID)

	b.mu.Lock()
	defer b.mu.Unlock()

	if subscribers, ok := b.clients[key]; ok {
		if _, exists := subscribers[ch]; exists {
			delete(subscribers, ch)
			close(ch)
			b.logger.Debug("client unsubscribed from SSE", "tenant_id", tenantID, "session_id", sessionID, "remaining_subscribers", len(subscribers))
		}

		if len(subscribers) == 0 {
			delete(b.clients, key)
		}
	}
}

// Publish broadcasts an event to all connected clients for the given session.
func (b *SSEBroker) Publish(tenantID, sessionID string, eventType string, data any) string {
	evt := SSEEvent{
		ID:        b.nextEventID(),
		Type:      eventType,
		Data:      data,
		CreatedAt: time.Now().UTC(),
	}
	if _, err := marshalSSEData(evt); err != nil {
		b.logger.Error("failed to marshal SSE event", "error", err)
		return ""
	}

	b.mu.Lock()
	b.storeReplayLocked(sseStreamKey(tenantID, sessionID), evt)
	subscribers := cloneSubscribers(b.clients[sseStreamKey(tenantID, sessionID)])
	b.mu.Unlock()

	if len(subscribers) == 0 {
		return evt.ID
	}

	for _, ch := range subscribers {
		select {
		case ch <- evt:
			// Sent successfully
		default:
			// Channel is full, meaning the client is too slow or dropped.
			// The HTTP handler will eventually notice the closed connection and call Unsubscribe.
			b.logger.Warn("dropping SSE event for slow client", "tenant_id", tenantID, "session_id", sessionID)
		}
	}
	return evt.ID
}

// PublishToAll broadcasts an event to ALL connected clients across ALL sessions.
func (b *SSEBroker) PublishToAll(eventType string, data any) string {
	evt := SSEEvent{
		ID:        b.nextEventID(),
		Type:      eventType,
		Data:      data,
		CreatedAt: time.Now().UTC(),
	}
	if _, err := marshalSSEData(evt); err != nil {
		b.logger.Error("failed to marshal SSE event", "error", err)
		return ""
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	for _, subscribers := range b.clients {
		for ch := range subscribers {
			select {
			case ch <- evt:
			default:
			}
		}
	}
	return evt.ID
}

func sseStreamKey(tenantID, sessionID string) string {
	return fmt.Sprintf("%s/%s", tenantID, sessionID)
}

func (b *SSEBroker) nextEventID() string {
	return fmt.Sprintf("stream-%d", b.sequence.Add(1))
}

func (b *SSEBroker) storeReplayLocked(key string, event SSEEvent) {
	events := append(b.replay[key], event)
	if len(events) > b.replayLimit {
		events = append([]SSEEvent(nil), events[len(events)-b.replayLimit:]...)
	}
	b.replay[key] = events
}

func (b *SSEBroker) replayLocked(key, lastEventID string) SSEReplay {
	result := SSEReplay{LastEventID: lastEventID}
	events := b.replay[key]
	if len(events) == 0 {
		if lastEventID != "" {
			result.GapDetected = true
		}
		return result
	}
	result.AvailableEvents = len(events)
	result.OldestEventID = events[0].ID
	result.NewestEventID = events[len(events)-1].ID

	start := 0
	if lastEventID != "" {
		found := false
		for i, event := range events {
			if event.ID == lastEventID {
				start = i + 1
				found = true
				break
			}
		}
		if !found {
			result.GapDetected = true
		}
	}
	result.Events = append([]SSEEvent(nil), events[start:]...)
	result.ReplayedEvents = len(result.Events)
	return result
}

func marshalSSEData(data any) ([]byte, error) {
	return json.Marshal(data)
}

func cloneSubscribers(subscribers map[chan SSEEvent]bool) []chan SSEEvent {
	if len(subscribers) == 0 {
		return nil
	}
	out := make([]chan SSEEvent, 0, len(subscribers))
	for ch := range subscribers {
		out = append(out, ch)
	}
	return out
}
