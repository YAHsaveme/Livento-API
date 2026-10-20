package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	costTenant = "11111111-1111-4111-8111-111111111111"
	costStream = "22222222-2222-4222-8222-222222222222"
)

func costEvent(mutate func(*domain.AIWebhookEvent)) domain.AIWebhookEvent {
	e := domain.AIWebhookEvent{
		EventID: "uk:abc", EventType: domain.AIEventCostReported, EventVersion: "1.0", TenantID: costTenant,
		StreamID: costStream, AISessionID: "rt-1", RequestID: "req-1", Timestamp: time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"schema": domain.CostSchemaV1, "cost_kind": "LLM", "cost_key": "call-1", "generation": "gen-1",
			"provider": "openai", "model": "gpt-x", "usage_source": "provider",
			"input_tokens": float64(120), "output_tokens": float64(30), "occurred_at": "2026-10-20T00:00:01Z",
		},
	}
	if mutate != nil {
		mutate(&e)
	}
	return e
}

func TestParseSessionCostEvent(t *testing.T) {
	ok, err := ParseSessionCostEvent(costEvent(nil))
	if err != nil || ok.InputTokens == nil || *ok.InputTokens != 120 || ok.ContentHash == "" || ok.Generation != "gen-1" {
		t.Fatalf("valid event: %+v %v", ok, err)
	}
	again, _ := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) { e.EventID = "uk:other"; e.Timestamp = e.Timestamp.Add(time.Hour) }))
	if again.ContentHash != ok.ContentHash {
		t.Fatal("the content hash must depend on the measured content only, not on the envelope")
	}
	set := func(k string, v any) func(*domain.AIWebhookEvent) {
		return func(e *domain.AIWebhookEvent) { e.Payload[k] = v }
	}
	del := func(k string) func(*domain.AIWebhookEvent) {
		return func(e *domain.AIWebhookEvent) { delete(e.Payload, k) }
	}
	bad := map[string]func(*domain.AIWebhookEvent){
		"tenant not a uuid":                  func(e *domain.AIWebhookEvent) { e.TenantID = "tenant-1" },
		"missing stream":                     func(e *domain.AIWebhookEvent) { e.StreamID = "" },
		"missing runtime session":            func(e *domain.AIWebhookEvent) { e.AISessionID = "" },
		"missing generation":                 del("generation"),
		"wrong schema":                       set("schema", "other"),
		"unknown kind":                       set("cost_kind", "GPU"),
		"missing key":                        del("cost_key"),
		"bad time":                           set("occurred_at", "yesterday"),
		"negative tokens":                    set("input_tokens", float64(-1)),
		"fractional tokens":                  set("input_tokens", 1.5),
		"string tokens":                      set("input_tokens", "12"),
		"only one token count":               del("output_tokens"),
		"money in the payload":               set("cost_usd", 0.01),
		"billable quantity":                  set("billable_quantity", 3),
		"credit movement":                    set("credits", 1),
		"measured tokens are not provider's": set("usage_source", "measured"),
		"no tokens but provider":             func(e *domain.AIWebhookEvent) { delete(e.Payload, "input_tokens"); delete(e.Payload, "output_tokens") },
		"seconds on LLM":                     set("seconds", float64(4)),
		"characters on LLM":                  set("characters", float64(4)),
		"AVATAR without seconds": func(e *domain.AIWebhookEvent) {
			e.Payload["cost_kind"] = "AVATAR"
			delete(e.Payload, "input_tokens")
			delete(e.Payload, "output_tokens")
			e.Payload["usage_source"] = "measured"
		},
		"TTS without quantity": func(e *domain.AIWebhookEvent) {
			e.Payload["cost_kind"] = "TTS"
			delete(e.Payload, "input_tokens")
			delete(e.Payload, "output_tokens")
			e.Payload["usage_source"] = "measured"
		},
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseSessionCostEvent(costEvent(mutate)); !errors.Is(err, domain.ErrSessionCostRejected) {
				t.Fatalf("want rejection, got %v", err)
			}
		})
	}
	// LLM without provider tokens is stored as unknown, never as 0 and never as measured.
	unknown, err := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) {
		delete(e.Payload, "input_tokens")
		delete(e.Payload, "output_tokens")
		e.Payload["usage_source"] = "unknown"
	}))
	if err != nil || unknown.InputTokens != nil || unknown.OutputTokens != nil {
		t.Fatalf("unknown LLM usage: %+v %v", unknown, err)
	}
	avatar, err := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) {
		e.Payload = map[string]any{"schema": domain.CostSchemaV1, "cost_kind": "AVATAR", "cost_key": "ls-1:0", "generation": "gen-1",
			"provider": "lemonslice", "usage_source": "measured", "seconds": 59.9996, "occurred_at": "2026-10-20T00:01:00Z"}
	}))
	if err != nil || avatar.Seconds == nil || *avatar.Seconds != 60 {
		t.Fatalf("avatar slice: %+v %v", avatar, err)
	}
}

type fakeCostStore struct {
	calls   []domain.SessionCostEvent
	outcome domain.SessionCostOutcome
	err     error
}

func (s *fakeCostStore) IngestSessionCost(_ context.Context, e domain.SessionCostEvent) (domain.SessionCostOutcome, error) {
	s.calls = append(s.calls, e)
	return s.outcome, s.err
}

func processCost(t *testing.T, costs domain.SessionCostStore, event domain.AIWebhookEvent) (*fakeAIWebhookStore, *fakeAIWebhookPublisher, *fakeAIWebhookProcessor, error) {
	t.Helper()
	store, publisher, processor := &fakeAIWebhookStore{}, &fakeAIWebhookPublisher{}, &fakeAIWebhookProcessor{}
	opts := AIWebhookReceiverOptions{Clock: func() time.Time { return time.Date(2026, 10, 20, 0, 5, 0, 0, time.UTC) }}
	if costs != nil {
		opts.Costs = costs
	}
	r := NewAIWebhookReceiver(processor, store, publisher, nil, opts)
	return store, publisher, processor, r.Process(context.Background(), event)
}

// Regression: a cost event must never reach Kafka (so never usage-service billing_usage_*, live credit, analytics or the
// realtime gateway, which are all topic consumers), never the generation processor, with ingest on or off.
func TestCostEventIsNeverPublishedOrProcessedAsGeneration(t *testing.T) {
	if topic := topicForAIWebhookEvent(domain.AIEventCostReported); topic != "" {
		t.Fatalf("ai.cost.reported must have no topic, got %q", topic)
	}
	if shouldProcessGenerationWebhook(domain.AIEventCostReported) {
		t.Fatal("ai.cost.reported must not enter the generation processor")
	}
	if topicForAIWebhookEvent(domain.AIEventUsageReported) != domain.AIEventUsageReported {
		t.Fatal("the legacy usage event keeps its topic")
	}
	for name, costs := range map[string]domain.SessionCostStore{"off": nil, "on": &fakeCostStore{outcome: domain.SessionCostInserted}} {
		t.Run(name, func(t *testing.T) {
			store, publisher, processor, err := processCost(t, costs, costEvent(nil))
			if err != nil {
				t.Fatal(err)
			}
			if len(publisher.topics) != 0 || len(publisher.events) != 0 {
				t.Fatalf("published %v", publisher.topics)
			}
			if processor.calls != 0 {
				t.Fatal("generation processor was called")
			}
			if store.processedEvent != "uk:abc" {
				t.Fatal("the webhook claim must be marked processed")
			}
		})
	}
}

func TestCostIngestFlagOffTouchesNothing(t *testing.T) {
	// No store configured: the event is only recorded like any unknown type.
	if _, _, _, err := processCost(t, nil, costEvent(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestCostIngestOutcomes(t *testing.T) {
	t.Run("insert then replay both succeed", func(t *testing.T) {
		costs := &fakeCostStore{outcome: domain.SessionCostInserted}
		if _, _, _, err := processCost(t, costs, costEvent(nil)); err != nil {
			t.Fatal(err)
		}
		costs.outcome = domain.SessionCostDuplicate
		if _, _, _, err := processCost(t, costs, costEvent(nil)); err != nil || len(costs.calls) != 2 {
			t.Fatalf("replay: %v calls=%d", err, len(costs.calls))
		}
	})
	t.Run("malformed event is rejected without touching the store and marked processed", func(t *testing.T) {
		costs := &fakeCostStore{}
		store, _, _, err := processCost(t, costs, costEvent(func(e *domain.AIWebhookEvent) { e.StreamID = "not-a-uuid" }))
		if err != nil || len(costs.calls) != 0 || store.processedEvent == "" {
			t.Fatalf("err=%v calls=%d processed=%q", err, len(costs.calls), store.processedEvent)
		}
	})
	t.Run("identity mismatch is permanent: processed, not a retry", func(t *testing.T) {
		costs := &fakeCostStore{err: errors.Join(domain.ErrSessionCostRejected)}
		store, _, _, err := processCost(t, costs, costEvent(nil))
		if err != nil || store.processedEvent == "" || store.failedEvent != "" {
			t.Fatalf("err=%v processed=%q failed=%q", err, store.processedEvent, store.failedEvent)
		}
	})
	t.Run("a different content under the same key is an error and the claim is marked failed", func(t *testing.T) {
		costs := &fakeCostStore{err: domain.ErrSessionCostConflict}
		store, _, _, err := processCost(t, costs, costEvent(nil))
		if !errors.Is(err, domain.ErrSessionCostConflict) || store.failedEvent != "uk:abc" || store.processedEvent != "" {
			t.Fatalf("err=%v failed=%q processed=%q", err, store.failedEvent, store.processedEvent)
		}
	})
	t.Run("a storage outage is retryable", func(t *testing.T) {
		costs := &fakeCostStore{err: errors.New("connection reset")}
		store, _, _, err := processCost(t, costs, costEvent(nil))
		if err == nil || store.failedEvent == "" {
			t.Fatalf("err=%v failed=%q", err, store.failedEvent)
		}
	})
}
