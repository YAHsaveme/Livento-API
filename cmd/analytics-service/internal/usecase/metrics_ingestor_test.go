package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

func TestIngestorBuildsViewerCountFact(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	writer := &captureWriter{}
	ingestor := NewIngestor(writer, "salt", func() time.Time { return now })
	event := eventbus.Event{
		EventID: "viewer-snapshot-1", EventType: "platform.viewer.count.updated", TenantID: "tenant-1",
		SessionID: "session-1", OccurredAt: now, Payload: map[string]any{
			"platform": "tiktok", "viewer_count": float64(321), "source": "webhook",
		},
	}
	if err := ingestor.Ingest(context.Background(), event, domain.KafkaMetadata{}); err != nil {
		t.Fatal(err)
	}
	if writer.event.Viewers == nil || writer.event.Viewers.ViewerCount != 321 || writer.event.Viewers.Platform != "tiktok" {
		t.Fatalf("viewer fact = %#v", writer.event.Viewers)
	}
}

func TestIngestorParsesExactUsageCostMicros(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	writer := &captureWriter{}
	ingestor := NewIngestor(writer, "salt", func() time.Time { return now })
	event := eventbus.Event{
		EventID: "usage-1", EventType: "livestream.billing.usage.recorded", TenantID: "tenant-1",
		OccurredAt: now, Payload: map[string]any{
			"source_event_id": "provider-request-1", "usage_type": "tokens", "quantity": float64(100),
			"billable_quantity": float64(100), "unit": "token",
			"metadata": map[string]any{"cost_usd": "0.123456", "provider": "openai", "model_id": "gpt-live"},
		},
	}
	if err := ingestor.Ingest(context.Background(), event, domain.KafkaMetadata{}); err != nil {
		t.Fatal(err)
	}
	usage := writer.event.Usage
	if usage == nil || usage.CostMicros != 123_456 || usage.Provider != "openai" || usage.ModelID != "gpt-live" {
		t.Fatalf("usage fact = %#v", usage)
	}
}
