package usecase

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type captureWriter struct{ event domain.AnalyticsEvent }

func (w *captureWriter) WriteEvent(_ context.Context, event domain.AnalyticsEvent) error {
	w.event = event
	return nil
}

func TestIngestorBuildsTenantScopedEngagementFact(t *testing.T) {
	writer := &captureWriter{}
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	ingestor := NewIngestor(writer, "secret", func() time.Time { return now })
	event := eventbus.Event{
		EventID: "evt-1", EventType: "livestream.chat.message.received", EventVersion: "1.0",
		TenantID: "tenant-1", SessionID: "stream-1", OccurredAt: now.Add(-time.Second),
		Payload: map[string]any{"platform": "tiktok", "user_id": "viewer-1", "message": "nội dung riêng tư", "message_id": "msg-1", "metadata": map[string]any{"platform_event_type": "question"}},
	}

	if err := ingestor.Ingest(context.Background(), event, domain.KafkaMetadata{Topic: event.EventType, Partition: 2, Offset: 10}); err != nil {
		t.Fatalf("Ingest() error = %v", err)
	}
	if writer.event.Engagement == nil || writer.event.Engagement.EngagementType != "question" {
		t.Fatalf("engagement = %#v", writer.event.Engagement)
	}
	if writer.event.Engagement.ViewerIDHash == "" || writer.event.Engagement.ViewerIDHash == "viewer-1" {
		t.Fatalf("viewer hash was not pseudonymized: %q", writer.event.Engagement.ViewerIDHash)
	}
	if writer.event.Raw.Kafka.Offset != 10 || writer.event.Raw.PayloadHash == "" {
		t.Fatalf("raw event metadata = %#v", writer.event.Raw)
	}
	if strings.Contains(writer.event.Raw.Payload, "viewer-1") || strings.Contains(writer.event.Raw.Payload, "nội dung riêng tư") {
		t.Fatalf("raw payload still contains engagement PII: %s", writer.event.Raw.Payload)
	}
}

func TestIngestorRejectsMissingTenant(t *testing.T) {
	ingestor := NewIngestor(&captureWriter{}, "secret", nil)
	err := ingestor.Ingest(context.Background(), eventbus.Event{EventID: "evt", EventType: "ai.usage.reported", OccurredAt: time.Now()}, domain.KafkaMetadata{})
	if err == nil {
		t.Fatal("expected validation error")
	}
}
