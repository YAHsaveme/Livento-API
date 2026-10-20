package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

var costEventIDFixture = CostEventID(costTenant, costStream, "rt-1", "gen-1", "LLM", "call-1")

const (
	costTenant = "11111111-1111-4111-8111-111111111111"
	costStream = "22222222-2222-4222-8222-222222222222"
)

func costEvent(mutate func(*domain.AIWebhookEvent)) domain.AIWebhookEvent {
	e := domain.AIWebhookEvent{
		EventType: domain.AIEventCostReported, EventVersion: "1.0", TenantID: costTenant,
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
	return sealCostID(e)
}

// sealCostID derives the id the Runtime would send for the event's identity and key.
func sealCostID(e domain.AIWebhookEvent) domain.AIWebhookEvent {
	kind, _ := e.Payload["cost_kind"].(string)
	key, _ := e.Payload["cost_key"].(string)
	gen, _ := e.Payload["generation"].(string)
	e.EventID = CostEventID(e.TenantID, e.StreamID, e.AISessionID, gen, kind, key)
	return e
}

func TestParseSessionCostEvent(t *testing.T) {
	ok, err := ParseSessionCostEvent(costEvent(nil))
	if err != nil || ok.InputTokens == nil || *ok.InputTokens != 120 || ok.ContentHash == "" || ok.Generation != "gen-1" {
		t.Fatalf("valid event: %+v %v", ok, err)
	}
	again, _ := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) { e.Timestamp = e.Timestamp.Add(time.Hour); e.RequestID = "other" }))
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
			"provider": "lemonslice", "usage_source": "measured", "seconds": 59.9996, "occurred_at": "2026-10-20T00:01:00Z",
			"window": map[string]any{"started_at": "2026-10-20T00:00:00Z", "ended_at": "2026-10-20T00:01:00Z"}}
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
			if store.processedEvent != costEventIDFixture {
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
		if !errors.Is(err, domain.ErrSessionCostConflict) || store.failedEvent != costEventIDFixture || store.processedEvent != "" {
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

// Golden vectors produced by the Runtime's own cost_event_id (usage_evidence/envelope.py); both sides must agree byte for byte.
func TestCostEventIDMatchesRuntimeGoldenVectors(t *testing.T) {
	for _, v := range []struct{ tenant, stream, runtime, gen, kind, key, want string }{
		{costTenant, costStream, "rt-1", "gen-1", "LLM", "call-1", "uk:32a2ab643c4a3874055d4b0a6b16725683bb374347fe0efba918ce6be4dffeec"},
		{costTenant, costStream, "rt-é界", "gen:1", "TTS", "utt:3:2:1", "uk:fb824e75b1081612220a147eb8899c576402a6210a19499fa0450d3f84df6667"},
	} {
		if got := CostEventID(v.tenant, v.stream, v.runtime, v.gen, v.kind, v.key); got != v.want {
			t.Fatalf("%s/%s: got %s want %s", v.kind, v.key, got, v.want)
		}
	}
	if CostEventID("ab", "c", "", "", "", "") == CostEventID("a", "bc", "", "", "", "") {
		t.Fatal("length prefixing must separate neighbouring values")
	}
}

func TestCostEventWithAWrongIDIsRejected(t *testing.T) {
	for name, mutate := range map[string]func(*domain.AIWebhookEvent){
		"random id": func(e *domain.AIWebhookEvent) { e.EventID = "uk:abc" },
		"id of another key": func(e *domain.AIWebhookEvent) {
			e.EventID = CostEventID(costTenant, costStream, "rt-1", "gen-1", "LLM", "call-2")
		},
		"id of another tenant": func(e *domain.AIWebhookEvent) {
			e.EventID = CostEventID(costStream, costStream, "rt-1", "gen-1", "LLM", "call-1")
		},
	} {
		e := costEvent(nil)
		mutate(&e)
		if _, err := ParseSessionCostEvent(e); !errors.Is(err, domain.ErrSessionCostRejected) {
			t.Fatalf("%s: want rejection, got %v", name, err)
		}
	}
}

func TestCostEventUndeclaredFieldsAndHashSensitivity(t *testing.T) {
	if _, err := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) { e.Payload["note"] = "x" })); !errors.Is(err, domain.ErrSessionCostRejected) {
		t.Fatalf("undeclared payload key must be rejected: %v", err)
	}
	base, err := ParseSessionCostEvent(costEvent(nil))
	if err != nil {
		t.Fatal(err)
	}
	// Any byte that changes the payload changes the hash, including declared fields that are not stored.
	for name, mutate := range map[string]func(*domain.AIWebhookEvent){
		"provider":    func(e *domain.AIWebhookEvent) { e.Payload["provider"] = "openai2" },
		"model":       func(e *domain.AIWebhookEvent) { e.Payload["model"] = "gpt-y" },
		"tokens":      func(e *domain.AIWebhookEvent) { e.Payload["input_tokens"] = float64(121) },
		"time":        func(e *domain.AIWebhookEvent) { e.Payload["occurred_at"] = "2026-10-20T00:00:02Z" },
		"producer id": func(e *domain.AIWebhookEvent) { e.Payload["producer_id"] = "other" },
	} {
		got, err := ParseSessionCostEvent(costEvent(mutate))
		if err != nil || got.ContentHash == base.ContentHash {
			t.Fatalf("%s must change the content hash (err=%v)", name, err)
		}
	}
	// Moving text across the provider/model boundary never collides.
	a, _ := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) { e.Payload["provider"], e.Payload["model"] = "a", "b|c" }))
	b, _ := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) { e.Payload["provider"], e.Payload["model"] = "a|b", "c" }))
	c, _ := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) { e.Payload["provider"], e.Payload["model"] = "ab", "c" }))
	if a.ContentHash == b.ContentHash || b.ContentHash == c.ContentHash || a.ContentHash == c.ContentHash {
		t.Fatal("boundary-shifting strings must not share a hash")
	}
}

func TestCostBodyRejectsRepeatedKeysAndUndeclaredEnvelopeKeys(t *testing.T) {
	ok := `{"event_id":"e","event_type":"ai.cost.reported","tenant_id":"t","payload":{"cost_key":"k","list":[{"a":1},{"a":2}]}}`
	var env map[string]any
	_ = json.Unmarshal([]byte(ok), &env)
	if err := checkCostBody([]byte(ok), env); err != nil {
		t.Fatalf("valid body: %v", err)
	}
	for name, body := range map[string]string{
		"repeated top key":     `{"event_id":"e","event_id":"f","event_type":"ai.cost.reported"}`,
		"repeated payload key": `{"event_type":"ai.cost.reported","payload":{"cost_key":"a","cost_key":"b"}}`,
		"repeated nested key":  `{"event_type":"ai.cost.reported","payload":{"window":{"x":1,"x":2}}}`,
		"extra envelope key":   `{"event_type":"ai.cost.reported","extra":1}`,
	} {
		var e map[string]any
		_ = json.Unmarshal([]byte(body), &e)
		if err := checkCostBody([]byte(body), e); !errors.Is(err, domain.ErrAIWebhookInvalid) {
			t.Fatalf("%s: want invalid, got %v", name, err)
		}
	}
}

func TestCostPayloadKeysAreAllowlistedPerKind(t *testing.T) {
	for name, mutate := range map[string]func(*domain.AIWebhookEvent){
		"synth_ms on LLM": func(e *domain.AIWebhookEvent) { e.Payload["synth_ms"] = float64(5) },
		"window on LLM":   func(e *domain.AIWebhookEvent) { e.Payload["window"] = map[string]any{} },
	} {
		if _, err := ParseSessionCostEvent(costEvent(mutate)); !errors.Is(err, domain.ErrSessionCostRejected) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	avatar := func(source string, extra map[string]any) func(*domain.AIWebhookEvent) {
		return func(e *domain.AIWebhookEvent) {
			e.Payload = map[string]any{"schema": domain.CostSchemaV1, "cost_kind": "AVATAR", "cost_key": "ls-1", "generation": "gen-1",
				"provider": "lemonslice", "model": "", "usage_source": source, "seconds": 61.0, "occurred_at": "2026-10-20T00:01:00Z",
				"producer_id": "runtime", "provider_session_id": "ls-1", "window": map[string]any{"started_at": "2026-10-20T00:00:00Z", "ended_at": "2026-10-20T00:01:01Z"}}
			for k, v := range extra {
				e.Payload[k] = v
			}
		}
	}
	for _, source := range []string{"measured", "derived"} {
		if _, err := ParseSessionCostEvent(costEvent(avatar(source, nil))); err != nil {
			t.Fatalf("AVATAR %s: %v", source, err)
		}
	}
	if _, err := ParseSessionCostEvent(costEvent(avatar("derived", map[string]any{"slice_index": 0.0}))); !errors.Is(err, domain.ErrSessionCostRejected) {
		t.Fatal("slice_index is not part of the contract")
	}
	for name, window := range map[string]any{
		"extra key":         map[string]any{"started_at": "2026-10-20T00:00:00Z", "ended_at": "2026-10-20T00:01:00Z", "x": 1.0},
		"missing":           nil,
		"empty object":      map[string]any{},
		"only started":      map[string]any{"started_at": "2026-10-20T00:00:00Z"},
		"only ended":        map[string]any{"ended_at": "2026-10-20T00:01:00Z"},
		"empty started":     map[string]any{"started_at": "", "ended_at": "2026-10-20T00:01:00Z"},
		"empty ended":       map[string]any{"started_at": "2026-10-20T00:00:00Z", "ended_at": ""},
		"null ended":        map[string]any{"started_at": "2026-10-20T00:00:00Z", "ended_at": nil},
		"bad timestamp":     map[string]any{"started_at": "yesterday", "ended_at": "2026-10-20T00:01:00Z"},
		"number timestamp":  map[string]any{"started_at": 1.0, "ended_at": 2.0},
		"ends before start": map[string]any{"started_at": "2026-10-20T00:02:00Z", "ended_at": "2026-10-20T00:01:00Z"},
		"not an object":     "2026-10-20T00:00:00Z",
	} {
		e := costEvent(avatar("derived", nil))
		e.Payload["window"] = window
		if window == nil {
			delete(e.Payload, "window")
		}
		if _, err := ParseSessionCostEvent(sealCostID(e)); !errors.Is(err, domain.ErrSessionCostRejected) {
			t.Fatalf("AVATAR window %s must be rejected, got %v", name, err)
		}
	}
	zero := costEvent(avatar("derived", map[string]any{"window": map[string]any{"started_at": "2026-10-20T00:00:00Z", "ended_at": "2026-10-20T00:00:00Z"}}))
	if _, err := ParseSessionCostEvent(zero); err != nil {
		t.Fatalf("started == ended is allowed: %v", err)
	}
	tts := func(e *domain.AIWebhookEvent) {
		e.Payload = map[string]any{"schema": domain.CostSchemaV1, "cost_kind": "TTS", "cost_key": "u:1:0", "generation": "gen-1", "provider": "selfhost",
			"model": "", "usage_source": "measured", "characters": 40.0, "audio_ms": 3000.0, "synth_ms": 900.0, "occurred_at": "2026-10-20T00:01:00Z", "producer_id": "runtime"}
	}
	if _, err := ParseSessionCostEvent(costEvent(tts)); err != nil {
		t.Fatalf("TTS: %v", err)
	}
	// LLM with explicit null tokens and usage_source unknown (what the Runtime sends without provider usage).
	if _, err := ParseSessionCostEvent(costEvent(func(e *domain.AIWebhookEvent) {
		e.Payload["input_tokens"], e.Payload["output_tokens"], e.Payload["usage_source"] = nil, nil, "unknown"
	})); err != nil {
		t.Fatalf("LLM unknown usage: %v", err)
	}
}

// Flag off (no cost store): a malformed or extended cost envelope takes the old path, exactly like any unknown event type.
func TestCostFlagOffAcceptsMalformedEnvelopeLikeAnyUnknownEvent(t *testing.T) {
	body := []byte(`{"event_id":"e-1","event_type":"ai.cost.reported","tenant_id":"t","request_id":"r","extra":1,"payload":{"a":1,"a":2}}`)
	for name, costs := range map[string]domain.SessionCostStore{"off": nil, "on": &fakeCostStore{}} {
		store, publisher := &fakeAIWebhookStore{}, &fakeAIWebhookPublisher{}
		r := NewAIWebhookReceiver(nil, store, publisher, nil, AIWebhookReceiverOptions{Costs: costs, Clock: func() time.Time { return time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC) }})
		res, err := r.Accept(context.Background(), domain.AIWebhookAcceptInput{Body: body, SignatureVerified: true})
		if name == "off" {
			if err != nil || !res.Acquired || store.claimedRecord == nil {
				t.Fatalf("flag off must accept and claim: %v %+v", err, res)
			}
			if err := r.Process(context.Background(), res.Event); err != nil || len(publisher.topics) != 0 {
				t.Fatalf("flag off must process quietly without publishing: %v %v", err, publisher.topics)
			}
		} else if !errors.Is(err, domain.ErrAIWebhookInvalid) {
			t.Fatalf("flag on must reject the malformed envelope: %v", err)
		}
	}
}
