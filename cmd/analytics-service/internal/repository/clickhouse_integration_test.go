//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	analyticsmigration "github.com/livento/livento/cmd/analytics-service/migrations"
	"github.com/livento/livento/pkg/eventbus"
)

func TestClickHouseWriteAndOverview(t *testing.T) {
	dsn := os.Getenv("CLICKHOUSE_TEST_DSN")
	if dsn == "" {
		t.Skip("CLICKHOUSE_TEST_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("clickhouse", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := analyticsmigration.New(db, analyticsmigration.Options{}).Up(ctx); err != nil {
		t.Fatal(err)
	}

	tenantID := fmt.Sprintf("integration-%d", time.Now().UnixNano())
	defer cleanupIntegrationTenant(t, db, tenantID)
	now := time.Now().UTC().Truncate(time.Millisecond)
	repo := NewClickHouseRepository(db)
	ingestor := usecase.NewIngestor(repo, "integration-salt", func() time.Time { return now })
	event := eventbus.Event{
		EventID: "event-start", EventType: "stream.session.started", EventVersion: "1.0", TenantID: tenantID,
		SessionID: "session-1", OccurredAt: now, Payload: map[string]any{"status": "live", "platform": "tiktok", "actual_start_at": now.Format(time.RFC3339Nano)},
	}
	if err := ingestor.Ingest(ctx, event, domain.KafkaMetadata{Topic: event.EventType, Partition: 0, Offset: 1}); err != nil {
		t.Fatal(err)
	}
	overview, err := repo.Overview(ctx, tenantID, domain.TimeRange{From: now.Add(-time.Minute), To: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if overview.StreamsStarted != 1 {
		t.Fatalf("streams_started = %d, want 1", overview.StreamsStarted)
	}
}

func TestClickHouseViewerLatencyAndCostQueries(t *testing.T) {
	dsn := os.Getenv("CLICKHOUSE_TEST_DSN")
	if dsn == "" {
		t.Skip("CLICKHOUSE_TEST_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("clickhouse", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := analyticsmigration.New(db, analyticsmigration.Options{}).Up(ctx); err != nil {
		t.Fatal(err)
	}

	tenantID := fmt.Sprintf("integration-metrics-%d", time.Now().UnixNano())
	defer cleanupIntegrationTenant(t, db, tenantID)
	now := time.Now().UTC().Truncate(time.Millisecond)
	repo := NewClickHouseRepository(db)
	ingestor := usecase.NewIngestor(repo, "integration-salt", func() time.Time { return now })
	events := []eventbus.Event{
		{
			EventID: "viewer-1", EventType: "platform.viewer.count.updated", TenantID: tenantID,
			SessionID: "session-1", OccurredAt: now.Add(-3 * time.Minute),
			Payload: map[string]any{"platform": "tiktok", "viewer_count": float64(120)},
		},
		{
			EventID: "viewer-2", EventType: "platform.viewer.count.updated", TenantID: tenantID,
			SessionID: "session-1", OccurredAt: now.Add(-2 * time.Minute),
			Payload: map[string]any{"platform": "tiktok", "viewer_count": float64(180)},
		},
		{
			EventID: "ai-latency-1", EventType: "ai.response.completed", TenantID: tenantID,
			SessionID: "session-1", OccurredAt: now.Add(-time.Minute),
			Payload: map[string]any{"model_id": "model-live", "latency_ms": float64(250)},
		},
		{
			EventID: "usage-cost-1", EventType: "livestream.billing.usage.recorded", TenantID: tenantID,
			SessionID: "session-1", OccurredAt: now,
			Payload: map[string]any{
				"source_event_id": "provider-request-1", "ledger_entry_id": "ledger-1",
				"usage_type": "tokens", "unit": "token", "quantity": float64(100), "billable_quantity": float64(100),
				"metadata": map[string]any{"cost_usd": "0.250000", "provider": "openai", "model_id": "model-live"},
			},
		},
		{
			EventID: "usage-cost-2", EventType: "livestream.billing.usage.recorded", TenantID: tenantID,
			SessionID: "session-1", OccurredAt: now,
			Payload: map[string]any{
				"source_event_id": "provider-request-1", "ledger_entry_id": "ledger-2",
				"usage_type": "gpu_seconds", "unit": "second", "quantity": float64(1), "billable_quantity": float64(1),
				"metadata": map[string]any{"cost_usd": "0.250000", "provider": "openai", "model_id": "model-live"},
			},
		},
	}
	for index, event := range events {
		if err := ingestor.Ingest(ctx, event, domain.KafkaMetadata{Topic: event.EventType, Offset: int64(index)}); err != nil {
			t.Fatalf("ingest %s: %v", event.EventID, err)
		}
	}
	period := domain.TimeRange{From: now.Add(-time.Hour), To: now.Add(time.Hour)}
	viewerSummary, _, err := repo.ViewerMetrics(ctx, tenantID, domain.ViewerQuery{Period: period, SessionID: "session-1", Platform: "tiktok", Interval: "5m"})
	if err != nil {
		t.Fatal(err)
	}
	if viewerSummary.LatestViewers != 180 || viewerSummary.PeakViewers != 180 || viewerSummary.SampleCount != 2 {
		t.Fatalf("viewer summary = %#v", viewerSummary)
	}
	latencySummary, _, err := repo.LatencyMetrics(ctx, tenantID, domain.LatencyQuery{Period: period, SessionID: "session-1", ModelID: "model-live", Interval: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	if latencySummary.SampleCount != 1 || latencySummary.P95MS != 250 {
		t.Fatalf("latency summary = %#v", latencySummary)
	}
	costSummary, _, groups, err := repo.CostMetrics(ctx, tenantID, domain.CostQuery{Period: period, SessionID: "session-1", GroupBy: "provider", Interval: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	if costSummary.TotalMicros != 250_000 || costSummary.EventCount != 1 {
		t.Fatalf("deduplicated cost summary = %#v", costSummary)
	}
	if len(groups) != 1 || groups[0].Key != "openai" || groups[0].CostMicros != 250_000 {
		t.Fatalf("cost groups = %#v", groups)
	}
}

func cleanupIntegrationTenant(t *testing.T, db *sql.DB, tenantID string) {
	t.Helper()
	for _, table := range []string{"viewer_count_events", "usage_events", "ai_events", "engagement_events", "moderation_events", "stream_events", "raw_events"} {
		query := fmt.Sprintf("ALTER TABLE %s DELETE WHERE tenant_id = ? SETTINGS mutations_sync = 1", table)
		if _, err := db.ExecContext(context.Background(), query, tenantID); err != nil {
			t.Logf("cleanup %s: %v", table, err)
		}
	}
}
