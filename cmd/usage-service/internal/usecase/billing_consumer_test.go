package usecase

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

const testTenantID = "11111111-1111-1111-1111-111111111111"

func TestBillingConsumerRecordsNestedAIUsageReported(t *testing.T) {
	now := time.Date(2026, 7, 5, 10, 0, 0, 0, time.UTC)
	repo := &fakeUsageRepository{}
	publisher := &fakeUsagePublisher{}
	consumer := NewBillingConsumer(repo, publisher, slog.Default(), BillingConsumerOptions{
		Clock: func() time.Time { return now },
	})

	result, err := consumer.HandleUsageEvent(context.Background(), eventbus.Event{
		EventID:      "evt-usage-1",
		EventType:    domain.TopicAIUsageReported,
		EventVersion: "1.0",
		TenantID:     testTenantID,
		OccurredAt:   now.Add(-time.Minute),
		Payload: map[string]any{
			"request_id":    "req-1",
			"ai_job_id":     "job-1",
			"ai_session_id": "ai-session-1",
			"stream_id":     "22222222-2222-2222-2222-222222222222",
			"payload": map[string]any{
				"model_id":          "livento-avatar-v1",
				"input_tokens":      100,
				"output_tokens":     50,
				"audio_duration_ms": 12500,
				"video_duration_ms": 30000,
				"gpu_seconds":       2.25,
				"storage_bytes":     1024,
			},
		},
	})
	if err != nil {
		t.Fatalf("HandleUsageEvent returned error: %v", err)
	}
	if result.Status != domain.ResultStatusRecorded {
		t.Fatalf("expected recorded result, got %q", result.Status)
	}
	if got, want := len(repo.entries), 4; got != want {
		t.Fatalf("expected %d ledger entries, got %d: %#v", want, got, repo.entries)
	}
	assertEntry(t, repo.entries, domain.UsageTypeTokens, 150, domain.UnitToken)
	assertEntry(t, repo.entries, domain.UsageTypeTTSSeconds, 12.5, domain.UnitSecond)
	assertEntry(t, repo.entries, domain.UsageTypeRecordingSeconds, 30, domain.UnitSecond)
	assertEntry(t, repo.entries, domain.UsageTypeGPUSeconds, 2.25, domain.UnitSecond)
	if got, want := repo.event.RequestID, "req-1"; got != want {
		t.Fatalf("expected request id %q, got %q", want, got)
	}
	if got, want := len(publisher.events), 4; got != want {
		t.Fatalf("expected %d usage recorded events, got %d", want, got)
	}
	for _, published := range publisher.events {
		if published.topic != domain.TopicBillingUsageRecorded {
			t.Fatalf("unexpected topic %q", published.topic)
		}
		payload, ok := published.event.Payload.(domain.UsageRecordedPayload)
		if !ok {
			t.Fatalf("unexpected published payload type %T", published.event.Payload)
		}
		if published.event.EventID != payload.LedgerEntryID {
			t.Fatalf("published event id %q must match ledger entry id %q", published.event.EventID, payload.LedgerEntryID)
		}
	}
}

func TestBillingConsumerRecordsCamelCaseGenerationUsage(t *testing.T) {
	now := time.Date(2026, 7, 5, 11, 0, 0, 0, time.UTC)
	repo := &fakeUsageRepository{}
	consumer := NewBillingConsumer(repo, nil, slog.Default(), BillingConsumerOptions{
		Clock: func() time.Time { return now },
	})

	_, err := consumer.HandleUsageEvent(context.Background(), eventbus.Event{
		EventID:   "evt-generation-1",
		EventType: domain.TopicLivestreamAIGenerationCompleted,
		TenantID:  testTenantID,
		Payload: map[string]any{
			"payload": map[string]any{
				"usage": map[string]any{
					"inputTokens":   320,
					"outputTokens":  180,
					"ttsCharacters": 900,
					"gpuSeconds":    "4.5",
				},
				"result": map[string]any{
					"videoUrl":   "https://cdn.example/video.mp4",
					"durationMs": 42500,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("HandleUsageEvent returned error: %v", err)
	}
	if got, want := len(repo.entries), 4; got != want {
		t.Fatalf("expected %d ledger entries, got %d: %#v", want, got, repo.entries)
	}
	assertEntry(t, repo.entries, domain.UsageTypeTokens, 500, domain.UnitToken)
	assertEntry(t, repo.entries, domain.UsageTypeTTSCharacters, 900, domain.UnitCharacter)
	assertEntry(t, repo.entries, domain.UsageTypeRecordingSeconds, 42.5, domain.UnitSecond)
	assertEntry(t, repo.entries, domain.UsageTypeGPUSeconds, 4.5, domain.UnitSecond)
}

func TestBillingConsumerRecordsCostOnlyEventWithProviderChargeID(t *testing.T) {
	now := time.Date(2026, 7, 11, 2, 0, 0, 0, time.UTC)
	repo := &fakeUsageRepository{}
	consumer := NewBillingConsumer(repo, nil, slog.Default(), BillingConsumerOptions{Clock: func() time.Time { return now }})
	result, err := consumer.HandleUsageEvent(context.Background(), eventbus.Event{
		EventID: "evt-cost-1", EventType: domain.TopicAIUsageReported, TenantID: testTenantID,
		Payload: map[string]any{
			"request_id": "request-1",
			"payload": map[string]any{
				"usage": map[string]any{"cost_usd": "0.123456", "charge_id": "charge-provider-1"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != domain.ResultStatusRecorded || !repo.called || len(repo.entries) != 0 {
		t.Fatalf("unexpected cost-only result: %#v entries=%d", result, len(repo.entries))
	}
	if repo.event.CostUSD != 123_456 || repo.event.CostIdempotencyKey != "charge-provider-1" {
		t.Fatalf("cost event = %d/%q", repo.event.CostUSD, repo.event.CostIdempotencyKey)
	}
}

func TestBillingConsumerSkipsUnsupportedEvent(t *testing.T) {
	repo := &fakeUsageRepository{}
	consumer := NewBillingConsumer(repo, nil, slog.Default(), BillingConsumerOptions{})

	result, err := consumer.HandleUsageEvent(context.Background(), eventbus.Event{
		EventID:   "evt-chat-1",
		EventType: "livestream.chat.message.received",
		TenantID:  testTenantID,
	})
	if err != nil {
		t.Fatalf("expected no error for unsupported event, got %v", err)
	}
	if result == nil || !result.Skipped || result.SkipReason != "unsupported_event_type" {
		t.Fatalf("expected unsupported skip result, got %#v", result)
	}
	if repo.called {
		t.Fatal("repository should not be called for unsupported event")
	}
}

func TestBillingConsumerRejectsMissingTenant(t *testing.T) {
	repo := &fakeUsageRepository{}
	consumer := NewBillingConsumer(repo, nil, slog.Default(), BillingConsumerOptions{})

	result, err := consumer.HandleUsageEvent(context.Background(), eventbus.Event{
		EventID:   "evt-usage-2",
		EventType: domain.TopicAIUsageReported,
		Payload: map[string]any{
			"payload": map[string]any{"input_tokens": 10},
		},
	})
	if !errors.Is(err, domain.ErrUsageEventInvalid) {
		t.Fatalf("expected ErrUsageEventInvalid, got %v", err)
	}
	if result == nil || !result.Skipped || result.SkipReason != "missing_tenant_id" {
		t.Fatalf("expected missing tenant skip result, got %#v", result)
	}
	if repo.called {
		t.Fatal("repository should not be called for invalid event")
	}
}

func TestBillingConsumerSkipsNoBillableUsage(t *testing.T) {
	repo := &fakeUsageRepository{}
	consumer := NewBillingConsumer(repo, nil, slog.Default(), BillingConsumerOptions{})

	result, err := consumer.HandleUsageEvent(context.Background(), eventbus.Event{
		EventID:   "evt-usage-3",
		EventType: domain.TopicAIUsageReported,
		TenantID:  testTenantID,
		Payload: map[string]any{
			"payload": map[string]any{"model_id": "livento-avatar-v1"},
		},
	})
	if err != nil {
		t.Fatalf("expected no error for no usage, got %v", err)
	}
	if result == nil || !result.Skipped || result.SkipReason != "no_billable_usage" {
		t.Fatalf("expected no billable usage skip result, got %#v", result)
	}
	if repo.called {
		t.Fatal("repository should not be called when there is no billable usage")
	}
}

type fakeUsageRepository struct {
	called  bool
	event   domain.UsageEvent
	entries []domain.UsageLedgerEntry
}

func (r *fakeUsageRepository) RecordUsage(_ context.Context, event domain.UsageEvent, entries []domain.UsageLedgerEntry) (*domain.RecordUsageResult, error) {
	r.called = true
	r.event = event
	r.entries = append([]domain.UsageLedgerEntry(nil), entries...)
	for i := range r.entries {
		r.entries[i].UsageEventID = event.ID
	}
	return &domain.RecordUsageResult{
		Status:          domain.ResultStatusRecorded,
		TenantID:        event.TenantID,
		UsageEventID:    event.ID,
		SourceEventID:   event.SourceEventID,
		EventInserted:   true,
		EntriesReceived: len(entries),
		EntriesInserted: len(entries),
		InsertedEntries: r.entries,
		RecordedEntries: r.entries,
	}, nil
}

type fakeUsagePublisher struct {
	events []publishedUsageEvent
}

type publishedUsageEvent struct {
	topic string
	event eventbus.Event
}

func (p *fakeUsagePublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	p.events = append(p.events, publishedUsageEvent{topic: topic, event: event})
	return nil
}

func assertEntry(t *testing.T, entries []domain.UsageLedgerEntry, usageType string, quantity float64, unit string) {
	t.Helper()
	for _, entry := range entries {
		if entry.UsageType == usageType {
			if entry.Quantity != quantity {
				t.Fatalf("expected %s quantity %.6f, got %.6f", usageType, quantity, entry.Quantity)
			}
			if entry.Unit != unit {
				t.Fatalf("expected %s unit %q, got %q", usageType, unit, entry.Unit)
			}
			if entry.IdempotencyKey == "" {
				t.Fatalf("expected %s idempotency key", usageType)
			}
			return
		}
	}
	t.Fatalf("missing usage entry type %q in %#v", usageType, entries)
}
