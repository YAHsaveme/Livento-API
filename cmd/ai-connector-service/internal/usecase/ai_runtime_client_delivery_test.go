package usecase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// deliveryProbe serves one fixed upstream body for a single-event live input.
func deliveryProbe(t *testing.T, body string) *HTTPAIRuntimeClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)
}

func deliveryRequest() domain.LiveChatInputRequest {
	return domain.LiveChatInputRequest{
		RequestID:      "req-chat-1",
		IdempotencyKey: "idem-1",
		TenantID:       "tenant-1",
		StreamID:       "stream-1",
		Input:          domain.LiveChatInput{Type: domain.LiveChatInputType, Message: "Hello"},
	}
}

func TestSubmitLiveInputFailsWhenUpstreamEventIsMissing(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":1,"events":[]}`)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want failure for absent per-event truth")
	}
}

func TestSubmitLiveInputFailsWhenUpstreamEventCountIsMismatched(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":1,"events":[
		{"event_id":"idem-1","status":"not_ready"},
		{"event_id":"idem-1","status":"routed"}
	]}`)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want failure for mismatched per-event count")
	}
}

func TestSubmitLiveInputFailsWhenEventIdentityMismatches(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":1,"events":[{"event_id":"other-event","status":"routed"}]}`)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want failure for mismatched event identity")
	}
}

func TestSubmitLiveInputPropagatesNotReadyVerbatim(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":0,"events":[
		{"event_id":"idem-1","status":"not_ready","reason":"no_coordinator"}
	]}`)

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v", err)
	}
	if resp.Status != domain.LiveChatDeliveryStatusNotReady {
		t.Fatalf("status = %q, want verbatim not_ready", resp.Status)
	}
}

func TestSubmitLiveInputReportsAbsentStatusAsUnknown(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":1,"events":[{"event_id":"idem-1"}]}`)

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v", err)
	}
	if resp.Status != domain.LiveChatDeliveryStatusUnknown {
		t.Fatalf("status = %q, want unknown, never accepted", resp.Status)
	}
}

func TestSubmitLiveInputNeverDerivesStatusFromBatchAcceptedCount(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":1,"events":[]}`)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want batch count not to imply acceptance")
	}
}

func TestSubmitLiveInputFailsOnMalformedJSON(t *testing.T) {
	client := deliveryProbe(t, `{"events": "not-a-list"}`)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want malformed response failure")
	}
}

// deliveryOutcomeProbe serves one fixed upstream body and records the raw
// request body, so a test can assert on the wire bytes rather than on a
// re-decoded struct that could hide a missing field.
func deliveryOutcomeProbe(t *testing.T, responseBody string) (*HTTPAIRuntimeClient, *map[string]any) {
	t.Helper()
	raw := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Errorf("decode raw request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseBody))
	}))
	t.Cleanup(server.Close)
	return NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil), &raw
}

// The opt-in is what makes the truthful outcome reachable: a Runtime that
// answers with the legacy shape (no per-event truth) must not be reported as
// delivered, and the flag must be what the request carries to get truth back.
func TestSubmitLiveInputOptsIntoDeliveryOutcomesAndNeverFakesAcceptance(t *testing.T) {
	client, raw := deliveryOutcomeProbe(t, `{"accepted":1,"events":[{"event_id":"idem-1","status":"not_ready"}]}`)

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v", err)
	}
	optedIn, ok := (*raw)["delivery_outcomes_v1"]
	if !ok {
		t.Fatalf("request body omitted delivery_outcomes_v1: %v", *raw)
	}
	if optedIn != true {
		t.Fatalf("delivery_outcomes_v1 = %v, want true", optedIn)
	}
	// The batch counter says 1 accepted; the per-event truth says not_ready.
	// The flag is what surfaced that truth, and it must win.
	if resp.Status != domain.LiveChatDeliveryStatusNotReady {
		t.Fatalf("status = %q, want verbatim not_ready from the opted-in response", resp.Status)
	}
}

// The Runtime defaults the opt-in to false, so a producer that omits it gets the
// legacy contract. The API must therefore carry the field explicitly rather than
// rely on any default.
func TestAIRuntimeEventsRequestOmitsOptInWhenNotRequested(t *testing.T) {
	body, err := json.Marshal(domain.AIRuntimeEventsRequest{Events: []domain.AIRuntimePlatformEvent{{EventID: "e-1"}}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, present := decoded["delivery_outcomes_v1"]; present {
		t.Fatalf("an un-opted-in request serialized the opt-in: %s", body)
	}
}

// A missing session is permanent: the Runtime answers 404 because the session
// does not exist or already ended, so no later attempt can succeed. It must
// come back as a terminal non_deliverable outcome, not a transport error the
// caller would burn its retry budget on.
func TestSubmitLiveInputTreatsMissingSessionAsPermanentNonDeliverable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"AI session not found"}`))
	}))
	t.Cleanup(server.Close)
	client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-gone", deliveryRequest())
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v, want a terminal outcome, not a transport error", err)
	}
	if resp.Status != domain.LiveChatDeliveryStatusNonDeliverable {
		t.Fatalf("status = %q, want non_deliverable for a missing session", resp.Status)
	}
	if resp.Reason != "AI session not found" {
		t.Fatalf("reason = %q, want the runtime detail preserved", resp.Reason)
	}
}

// Only 404 is permanent. Every other upstream failure stays a transport error
// so it is still retried — over-broad matching would silently drop work that a
// later attempt could have delivered.
func TestSubmitLiveInputKeepsOtherHTTPFailuresRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"detail":"boom"}`))
	}))
	t.Cleanup(server.Close)
	client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)

	if _, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest()); err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want a 500 to stay retryable")
	}
}

// The per-event reason must survive the transport hop; dropping it is how a
// refused delivery ends up with no explanation on its durable record.
func TestSubmitLiveInputPropagatesPerEventReason(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":0,"rejected":1,"events":[
		{"event_id":"idem-1","status":"rejected","reason":"moderation_blocked"}
	]}`)

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v", err)
	}
	if resp.Reason != "moderation_blocked" {
		t.Fatalf("reason = %q, want the runtime reason propagated", resp.Reason)
	}
}
