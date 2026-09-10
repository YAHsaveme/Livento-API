package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type recordingEventBusPublisher struct {
	topic string
	event eventbus.Event
}

func (p *recordingEventBusPublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	p.topic = topic
	p.event = event
	return nil
}

func TestKafkaSessionEventPublisherUsesEventTypeAsTopic(t *testing.T) {
	publisher := &recordingEventBusPublisher{}
	adapter := NewKafkaSessionEventPublisher(publisher, nil)
	occurredAt := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)

	err := adapter.PublishSessionEvent(context.Background(), domain.StreamLifecycleEvent{
		EventType:     domain.EventSessionStarted,
		EventVersion:  "1.0",
		TenantID:      "tenant-1",
		SessionID:     "sess-1",
		CorrelationID: "trace-1",
		OccurredAt:    occurredAt,
		Payload: map[string]any{
			"status": domain.StatusLive,
		},
	})
	if err != nil {
		t.Fatalf("PublishSessionEvent() error = %v", err)
	}
	if publisher.topic != domain.EventSessionStarted {
		t.Fatalf("topic = %s, want %s", publisher.topic, domain.EventSessionStarted)
	}
	if publisher.event.TenantID != "tenant-1" || publisher.event.SessionID != "sess-1" {
		t.Fatalf("tenant/session = %s/%s, want tenant-1/sess-1", publisher.event.TenantID, publisher.event.SessionID)
	}
	if publisher.event.CorrelationID != "trace-1" {
		t.Fatalf("correlation_id = %s, want trace-1", publisher.event.CorrelationID)
	}
	if !publisher.event.OccurredAt.Equal(occurredAt) {
		t.Fatalf("occurred_at = %s, want %s", publisher.event.OccurredAt, occurredAt)
	}
	if publisher.event.EventID == "" {
		t.Fatal("event_id is empty")
	}
}
