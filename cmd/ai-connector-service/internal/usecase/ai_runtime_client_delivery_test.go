package usecase

import (
	"context"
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
