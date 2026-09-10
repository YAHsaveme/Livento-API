package broker

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
)

type Options struct {
	SubscriberBuffer int
	ReplayLimit      int
	Logger           *slog.Logger
}

type PublishResult struct {
	Delivered int `json:"delivered"`
	Dropped   int `json:"dropped"`
}

type ReplayResult struct {
	Events            []domain.Event `json:"events"`
	LastEventID       string         `json:"last_event_id,omitempty"`
	GapDetected       bool           `json:"gap_detected"`
	OldestEventID     string         `json:"oldest_event_id,omitempty"`
	NewestEventID     string         `json:"newest_event_id,omitempty"`
	AvailableEvents   int            `json:"available_events"`
	ReplayedEvents    int            `json:"replayed_events"`
	ReplayUnavailable bool           `json:"replay_unavailable"`
}

type Stats struct {
	Subscribers int            `json:"subscribers"`
	ReplayKeys  int            `json:"replay_keys"`
	Published   uint64         `json:"published"`
	Delivered   uint64         `json:"delivered"`
	Dropped     uint64         `json:"dropped"`
	ByTenant    map[string]int `json:"by_tenant"`
}

type Hub struct {
	mu       sync.RWMutex
	subs     map[string]*Subscription
	replay   map[string][]domain.Event
	sequence atomic.Uint64

	subscriberBuffer int
	replayLimit      int
	logger           *slog.Logger
	published        atomic.Uint64
	delivered        atomic.Uint64
	dropped          atomic.Uint64
}

type Subscription struct {
	ID     string
	Filter domain.SubscriptionFilter
	C      <-chan domain.Event

	ch   chan domain.Event
	once sync.Once
	hub  *Hub
}

func NewHub(opts Options) *Hub {
	if opts.SubscriberBuffer <= 0 {
		opts.SubscriberBuffer = 128
	}
	if opts.ReplayLimit <= 0 {
		opts.ReplayLimit = 512
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Hub{
		subs:             make(map[string]*Subscription),
		replay:           make(map[string][]domain.Event),
		subscriberBuffer: opts.SubscriberBuffer,
		replayLimit:      opts.ReplayLimit,
		logger:           opts.Logger,
	}
}

func (h *Hub) Subscribe(filter domain.SubscriptionFilter) (*Subscription, ReplayResult, error) {
	filter.TenantID = strings.TrimSpace(filter.TenantID)
	filter.SessionID = strings.TrimSpace(filter.SessionID)
	filter.LastEventID = strings.TrimSpace(filter.LastEventID)
	if err := filter.Validate(); err != nil {
		return nil, ReplayResult{}, err
	}

	sub := &Subscription{
		ID:     uuid.NewString(),
		Filter: filter,
		ch:     make(chan domain.Event, h.subscriberBuffer),
		hub:    h,
	}
	sub.C = sub.ch

	h.mu.Lock()
	h.subs[sub.ID] = sub
	replay := h.replayLocked(filter)
	h.mu.Unlock()

	h.logger.Debug("SSE subscriber registered",
		"subscriber_id", sub.ID,
		"tenant_id", filter.TenantID,
		"session_id", filter.SessionID,
		"last_event_id", filter.LastEventID,
		"replay_count", replay.ReplayedEvents,
		"gap_detected", replay.GapDetected,
	)
	return sub, replay, nil
}

func (s *Subscription) Close() {
	s.once.Do(func() {
		s.hub.unsubscribe(s.ID)
	})
}

func (h *Hub) Publish(event domain.Event) (PublishResult, error) {
	event.EventID = strings.TrimSpace(event.EventID)
	event.EventType = strings.TrimSpace(event.EventType)
	event.EventVersion = strings.TrimSpace(event.EventVersion)
	event.TenantID = strings.TrimSpace(event.TenantID)
	event.SessionID = strings.TrimSpace(event.SessionID)
	if event.EventVersion == "" {
		event.EventVersion = domain.DefaultEventVersion
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	if err := event.Validate(); err != nil {
		return PublishResult{}, err
	}
	event.Sequence = h.sequence.Add(1)

	h.mu.Lock()
	h.storeReplayLocked(event)
	result := h.deliverLocked(event)
	h.mu.Unlock()

	h.published.Add(1)
	h.delivered.Add(uint64(result.Delivered))
	h.dropped.Add(uint64(result.Dropped))
	return result, nil
}

func (h *Hub) Stats() Stats {
	h.mu.RLock()
	defer h.mu.RUnlock()

	byTenant := make(map[string]int)
	for _, sub := range h.subs {
		byTenant[sub.Filter.TenantID]++
	}
	return Stats{
		Subscribers: len(h.subs),
		ReplayKeys:  len(h.replay),
		Published:   h.published.Load(),
		Delivered:   h.delivered.Load(),
		Dropped:     h.dropped.Load(),
		ByTenant:    byTenant,
	}
}

func (h *Hub) unsubscribe(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	sub, ok := h.subs[id]
	if !ok {
		return
	}
	delete(h.subs, id)
	close(sub.ch)
	h.logger.Debug("SSE subscriber removed",
		"subscriber_id", sub.ID,
		"tenant_id", sub.Filter.TenantID,
		"session_id", sub.Filter.SessionID,
	)
}

func (h *Hub) deliverLocked(event domain.Event) PublishResult {
	var result PublishResult
	for _, sub := range h.subs {
		if !sub.Filter.Allows(event) {
			continue
		}
		select {
		case sub.ch <- event:
			result.Delivered++
		default:
			result.Dropped++
			h.logger.Warn("dropping realtime event for slow subscriber",
				"subscriber_id", sub.ID,
				"tenant_id", event.TenantID,
				"session_id", event.SessionID,
				"event_id", event.EventID,
				"event_type", event.EventType,
			)
		}
	}
	return result
}

func (h *Hub) storeReplayLocked(event domain.Event) {
	h.appendReplayLocked(replayKey(event.TenantID, ""))
	if event.SessionID != "" {
		h.appendReplayLocked(replayKey(event.TenantID, event.SessionID))
	}

	tenantKey := replayKey(event.TenantID, "")
	h.replay[tenantKey][len(h.replay[tenantKey])-1] = event
	if event.SessionID != "" {
		sessionKey := replayKey(event.TenantID, event.SessionID)
		h.replay[sessionKey][len(h.replay[sessionKey])-1] = event
	}
}

func (h *Hub) appendReplayLocked(key string) {
	events := h.replay[key]
	events = append(events, domain.Event{})
	if len(events) > h.replayLimit {
		events = append([]domain.Event(nil), events[len(events)-h.replayLimit:]...)
	}
	h.replay[key] = events
}

func (h *Hub) replayLocked(filter domain.SubscriptionFilter) ReplayResult {
	result := ReplayResult{LastEventID: filter.LastEventID}
	if !filter.Replay {
		return result
	}
	key := replayKey(filter.TenantID, filter.SessionID)
	events := h.replay[key]
	if len(events) == 0 {
		if filter.LastEventID != "" {
			result.ReplayUnavailable = true
			result.GapDetected = true
		}
		return result
	}
	result.AvailableEvents = len(events)
	result.OldestEventID = events[0].EventID
	result.NewestEventID = events[len(events)-1].EventID

	start := 0
	if filter.LastEventID != "" {
		found := false
		for i, event := range events {
			if event.EventID == filter.LastEventID {
				start = i + 1
				found = true
				break
			}
		}
		if !found {
			result.GapDetected = true
			result.ReplayUnavailable = true
		}
	}

	out := make([]domain.Event, 0, len(events)-start)
	for _, event := range events[start:] {
		if filter.Allows(event) {
			out = append(out, event)
		}
	}
	result.Events = out
	result.ReplayedEvents = len(out)
	return result
}

func replayKey(tenantID, sessionID string) string {
	if sessionID == "" {
		return fmt.Sprintf("tenant:%s", tenantID)
	}
	return fmt.Sprintf("tenant:%s:session:%s", tenantID, sessionID)
}
