package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type RelayStatus string

const (
	RelayStatusRelayed   RelayStatus = "relayed"
	RelayStatusInvalid   RelayStatus = "invalid"
	RelayStatusDuplicate RelayStatus = "duplicate"
	RelayStatusFailed    RelayStatus = "failed"
)

type RelayOptions struct {
	DedupeWindow int
	Now          func() time.Time
}

type RelayResult struct {
	Status        RelayStatus          `json:"status"`
	Event         domain.Event         `json:"event,omitempty"`
	PublishResult broker.PublishResult `json:"publish_result,omitempty"`
	Error         string               `json:"error,omitempty"`
}

type Relay struct {
	hub    *broker.Hub
	logger *slog.Logger
	now    func() time.Time
	seen   *dedupeCache
}

func NewRelay(hub *broker.Hub, logger *slog.Logger) *Relay {
	return NewRelayWithOptions(hub, logger, RelayOptions{})
}

func NewRelayWithOptions(hub *broker.Hub, logger *slog.Logger, opts RelayOptions) *Relay {
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Relay{
		hub:    hub,
		logger: logger,
		now:    now,
		seen:   newDedupeCache(opts.DedupeWindow),
	}
}

func (r *Relay) Handle(ctx context.Context, busEvent eventbus.Event) error {
	_, err := r.HandleTopic(ctx, "", busEvent)
	return err
}

func (r *Relay) HandleTopic(ctx context.Context, sourceTopic string, busEvent eventbus.Event) (RelayResult, error) {
	event, err := NormalizeWithTopic(busEvent, r.now(), sourceTopic)
	if err != nil {
		r.logger.Warn("dropping invalid realtime event",
			"event_id", busEvent.EventID,
			"event_type", busEvent.EventType,
			"source_topic", sourceTopic,
			"error", err,
		)
		return RelayResult{Status: RelayStatusInvalid, Error: err.Error()}, nil
	}

	if r.seen.Seen(dedupeKey(event)) {
		r.logger.Debug("dropping duplicate realtime event",
			"event_id", event.EventID,
			"event_type", event.EventType,
			"tenant_id", event.TenantID,
			"session_id", event.SessionID,
			"source_topic", event.SourceTopic,
		)
		return RelayResult{Status: RelayStatusDuplicate, Event: event}, nil
	}

	result, err := r.hub.Publish(event)
	if err != nil {
		return RelayResult{Status: RelayStatusFailed, Event: event, Error: err.Error()}, err
	}
	r.logger.Debug("realtime event relayed",
		"event_id", event.EventID,
		"event_type", event.EventType,
		"tenant_id", event.TenantID,
		"session_id", event.SessionID,
		"source_topic", event.SourceTopic,
		"delivered", result.Delivered,
		"dropped", result.Dropped,
	)
	_ = ctx
	return RelayResult{Status: RelayStatusRelayed, Event: event, PublishResult: result}, nil
}

func Normalize(busEvent eventbus.Event, now time.Time) (domain.Event, error) {
	return NormalizeWithTopic(busEvent, now, "")
}

func NormalizeWithTopic(busEvent eventbus.Event, now time.Time, sourceTopic string) (domain.Event, error) {
	payload := normalizePayload(busEvent.Payload)
	tenantID := firstNonEmpty(busEvent.TenantID, payloadString(payload, "tenant_id", "tenantId"))
	sessionID := firstNonEmpty(
		busEvent.SessionID,
		payloadString(payload, "session_id", "sessionId", "stream_id", "streamId"),
		payloadNestedString(payload, "payload", "stream_id"),
		payloadNestedString(payload, "payload", "session_id"),
	)

	event := domain.Event{
		EventID:       firstNonEmpty(busEvent.EventID, payloadString(payload, "event_id", "eventId")),
		EventType:     firstNonEmpty(busEvent.EventType, payloadString(payload, "event_type", "eventType")),
		EventVersion:  firstNonEmpty(busEvent.EventVersion, domain.DefaultEventVersion),
		TenantID:      tenantID,
		SessionID:     sessionID,
		CorrelationID: busEvent.CorrelationID,
		OccurredAt:    busEvent.OccurredAt,
		SourceTopic:   firstNonEmpty(sourceTopic, payloadString(payload, "source_topic", "sourceTopic")),
		Payload:       payload,
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = now
	}
	if err := event.Validate(); err != nil {
		return domain.Event{}, fmt.Errorf("%w: %v", domain.ErrInvalidEvent, err)
	}
	return event, nil
}

func dedupeKey(event domain.Event) string {
	if strings.TrimSpace(event.EventID) == "" {
		return ""
	}
	return strings.Join([]string{
		strings.TrimSpace(event.TenantID),
		strings.TrimSpace(event.EventType),
		strings.TrimSpace(event.EventID),
	}, "\x00")
}

func normalizePayload(payload any) map[string]any {
	switch typed := payload.(type) {
	case nil:
		return nil
	case map[string]any:
		return cloneMap(typed)
	case map[string]string:
		out := make(map[string]any, len(typed))
		for key, value := range typed {
			out[key] = value
		}
		return out
	default:
		b, err := json.Marshal(typed)
		if err != nil {
			return map[string]any{"value": typed}
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			return map[string]any{"value": typed}
		}
		return out
	}
}

func cloneMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func payloadString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := payload[key]
		if !ok {
			continue
		}
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func payloadNestedString(payload map[string]any, objectKey, fieldKey string) string {
	object, ok := payload[objectKey].(map[string]any)
	if !ok {
		return ""
	}
	return payloadString(object, fieldKey)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
