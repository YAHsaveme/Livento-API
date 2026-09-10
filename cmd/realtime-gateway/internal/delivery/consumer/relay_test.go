package consumer

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

func TestNormalizeUsesEnvelopeFieldsFirst(t *testing.T) {
	occurredAt := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)
	event, err := Normalize(eventbus.Event{
		EventID:       "evt-1",
		EventType:     domain.TopicChatMessageReceived,
		EventVersion:  "1.0",
		TenantID:      "tenant-envelope",
		SessionID:     "sess-envelope",
		CorrelationID: "trace-1",
		OccurredAt:    occurredAt,
		Payload: map[string]any{
			"tenant_id":  "tenant-payload",
			"session_id": "sess-payload",
			"message":    "hello",
		},
	}, time.Now().UTC())
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if event.TenantID != "tenant-envelope" || event.SessionID != "sess-envelope" {
		t.Fatalf("tenant/session = %s/%s, want envelope values", event.TenantID, event.SessionID)
	}
	if event.CorrelationID != "trace-1" {
		t.Fatalf("correlation id = %s, want trace-1", event.CorrelationID)
	}
	if !event.OccurredAt.Equal(occurredAt) {
		t.Fatalf("occurred_at = %s, want %s", event.OccurredAt, occurredAt)
	}
}

func TestNormalizeFallsBackToPayloadStreamID(t *testing.T) {
	now := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)
	event, err := Normalize(eventbus.Event{
		EventID:   "evt-1",
		EventType: domain.TopicAIResponseReceived,
		TenantID:  "tenant-1",
		Payload: map[string]any{
			"payload": map[string]any{
				"stream_id": "stream-1",
			},
		},
	}, now)
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if event.SessionID != "stream-1" {
		t.Fatalf("session id = %s, want stream-1", event.SessionID)
	}
	if !event.OccurredAt.Equal(now) {
		t.Fatalf("occurred_at = %s, want fallback now", event.OccurredAt)
	}
}

func TestNormalizeRejectsMissingTenant(t *testing.T) {
	_, err := Normalize(eventbus.Event{
		EventID:   "evt-1",
		EventType: domain.TopicAIArtifactReady,
	}, time.Now().UTC())
	if err == nil {
		t.Fatal("Normalize() error = nil, want error")
	}
}

func TestRelayPushesEventIntoHubWithSourceTopic(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	sub, _, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:  "tenant-1",
		SessionID: "sess-1",
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	relay := NewRelayWithOptions(hub, nil, RelayOptions{DedupeWindow: 8})
	result, err := relay.HandleTopic(context.Background(), domain.TopicAIResponseReceived, eventbus.Event{
		EventID:   "evt-1",
		EventType: domain.TopicAIResponseReceived,
		TenantID:  "tenant-1",
		SessionID: "sess-1",
		Payload:   map[string]any{"text": "Xin chao"},
	})
	if err != nil {
		t.Fatalf("HandleTopic() error = %v", err)
	}
	if result.Status != RelayStatusRelayed || result.PublishResult.Delivered != 1 {
		t.Fatalf("result = %#v, want relayed delivered=1", result)
	}

	select {
	case got := <-sub.C:
		if got.EventID != "evt-1" || got.SourceTopic != domain.TopicAIResponseReceived {
			t.Fatalf("event = %#v, want evt-1 with source topic", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for relayed event")
	}
}

func TestRelayDeduplicatesEventsBeforeHubPublish(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	relay := NewRelayWithOptions(hub, nil, RelayOptions{DedupeWindow: 8})
	busEvent := eventbus.Event{
		EventID:   "evt-1",
		EventType: domain.TopicAIArtifactReady,
		TenantID:  "tenant-1",
		SessionID: "sess-1",
	}

	first, err := relay.HandleTopic(context.Background(), domain.TopicAIArtifactReady, busEvent)
	if err != nil {
		t.Fatalf("first HandleTopic() error = %v", err)
	}
	second, err := relay.HandleTopic(context.Background(), domain.TopicAIArtifactReady, busEvent)
	if err != nil {
		t.Fatalf("second HandleTopic() error = %v", err)
	}
	if first.Status != RelayStatusRelayed {
		t.Fatalf("first status = %s, want relayed", first.Status)
	}
	if second.Status != RelayStatusDuplicate {
		t.Fatalf("second status = %s, want duplicate", second.Status)
	}
	if stats := hub.Stats(); stats.Published != 1 {
		t.Fatalf("hub published = %d, want 1", stats.Published)
	}
}
