package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

// A 404 must not be treated as a final verdict at the transport layer. The
// same status code is produced by an upstream that is slow to bring the
// session up, so short-circuiting it here would close a comment that a later
// attempt could have delivered. Retryability is decided by the usecase, once
// the bounded budget is actually spent.
func TestSubmitLiveInputKeeps404Retryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"AI session not found"}`))
	}))
	t.Cleanup(server.Close)
	client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-gone", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want a 404 to stay retryable")
	}
	// The status has to survive as an AIRuntimeHTTPError: the usecase reads it
	// to name the missing session once the bounded budget is spent. A generic
	// error here would flatten a real cause into delivery_retry_exhausted.
	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("SubmitLiveInput() error = %v, want AIRuntimeHTTPError", err)
	}
	if httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("status code = %d, want %d", httpErr.StatusCode, http.StatusNotFound)
	}
}

// Every non-2xx upstream failure is a transport error, so the bounded retry
// decides what happens — never the transport layer picking a terminal verdict.
func TestSubmitLiveInputKeepsOtherHTTPFailuresRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"detail":"boom"}`))
	}))
	t.Cleanup(server.Close)
	client := NewHTTPAIRuntimeClient(server.URL, "", time.Second, nil)

	_, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err == nil {
		t.Fatal("SubmitLiveInput() error = nil, want a 500 to stay retryable")
	}
	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("SubmitLiveInput() error = %v, want AIRuntimeHTTPError", err)
	}
	if httpErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status code = %d, want %d", httpErr.StatusCode, http.StatusInternalServerError)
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

// The upstream detail is persisted as an audit reason, so shortening it must
// not leave invalid UTF-8 behind. Cutting by byte index splits a multi-byte
// rune — which Vietnamese text hits immediately — and the broken string then
// fails on the way into a text column.
func TestAIRuntimeErrorDetailTruncationKeepsValidUTF8(t *testing.T) {
	// "é" is 2 bytes and "ệ" is 3, so a byte-index cut lands inside a rune
	// and the result is not valid UTF-8. ASCII would never catch that.
	long := strings.Repeat("Việt ", maxRuntimeErrorDetailRunes/5+40)
	err := newAIRuntimeHTTPError(http.StatusBadRequest, []byte(`{"detail":`+strconv.Quote(long)+`}`))

	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("newAIRuntimeHTTPError() = %v, want AIRuntimeHTTPError", err)
	}
	if !utf8.ValidString(httpErr.Detail) {
		t.Fatalf("truncated detail is not valid UTF-8: %q", httpErr.Detail)
	}
	if got := utf8.RuneCountInString(httpErr.Detail); got != maxRuntimeErrorDetailRunes {
		t.Fatalf("detail rune count = %d, want %d", got, maxRuntimeErrorDetailRunes)
	}
}

// A detail whose byte length is exactly the rune budget would be cut to nothing
// by a byte-index truncation, silently losing the entire message.
func TestAIRuntimeErrorDetailTruncationKeepsExactRuneCount(t *testing.T) {
	// 256 two-byte runes: 512 bytes, i.e. exactly the old byte limit.
	exact := strings.Repeat("é", maxRuntimeErrorDetailRunes)
	err := newAIRuntimeHTTPError(http.StatusBadRequest, []byte(`{"detail":`+strconv.Quote(exact)+`}`))

	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("newAIRuntimeHTTPError() = %v, want AIRuntimeHTTPError", err)
	}
	if httpErr.Detail != exact {
		t.Fatalf("detail = %q (%d runes), want the whole string kept", httpErr.Detail, utf8.RuneCountInString(httpErr.Detail))
	}
}

func TestAIRuntimeErrorDetailHandlesEmptyAndInvalidInput(t *testing.T) {
	t.Run("empty body", func(t *testing.T) {
		err := newAIRuntimeHTTPError(http.StatusBadGateway, nil)
		var httpErr *AIRuntimeHTTPError
		if !errors.As(err, &httpErr) {
			t.Fatalf("newAIRuntimeHTTPError() = %v, want AIRuntimeHTTPError", err)
		}
		if httpErr.Detail != "" {
			t.Fatalf("detail = %q, want empty", httpErr.Detail)
		}
	})

	// A gateway that is not the AI Runtime answers with plain text or HTML, and
	// that reaches a text column verbatim. Invalid UTF-8 and NUL are both
	// refused by Postgres, so neither may survive truncation.
	t.Run("invalid utf8 from a non-json gateway", func(t *testing.T) {
		raw := []byte("upstream \xff\xfe broke")
		err := newAIRuntimeHTTPError(http.StatusBadGateway, raw)

		var httpErr *AIRuntimeHTTPError
		if !errors.As(err, &httpErr) {
			t.Fatalf("newAIRuntimeHTTPError() = %v, want AIRuntimeHTTPError", err)
		}
		if !utf8.ValidString(httpErr.Detail) {
			t.Fatalf("detail is not valid UTF-8: %q", httpErr.Detail)
		}
	})

	t.Run("nul byte is stripped", func(t *testing.T) {
		raw := []byte("session\x00gone")
		err := newAIRuntimeHTTPError(http.StatusBadGateway, raw)

		var httpErr *AIRuntimeHTTPError
		if !errors.As(err, &httpErr) {
			t.Fatalf("newAIRuntimeHTTPError() = %v, want AIRuntimeHTTPError", err)
		}
		if strings.ContainsRune(httpErr.Detail, 0) {
			t.Fatalf("detail still carries a NUL byte: %q", httpErr.Detail)
		}
		if !utf8.ValidString(httpErr.Detail) {
			t.Fatalf("detail is not valid UTF-8: %q", httpErr.Detail)
		}
	})
}

func TestAIRuntimeErrorDetailIsNotTruncatedWhenShort(t *testing.T) {
	err := newAIRuntimeHTTPError(http.StatusBadRequest, []byte(`{"detail":"AI session not found"}`))

	var httpErr *AIRuntimeHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("newAIRuntimeHTTPError() = %v, want AIRuntimeHTTPError", err)
	}
	if httpErr.Detail != "AI session not found" {
		t.Fatalf("detail = %q, want it untouched", httpErr.Detail)
	}
}

// Identity and protocol fields are compared exactly as received; they must
// never be repaired (NUL stripped, truncated) before the comparison.
func TestSubmitLiveInputEventIdentityIsComparedExactlyBeforeSanitizing(t *testing.T) {
	long := strings.Repeat("é", maxRuntimeErrorDetailRunes+44)
	short := strings.Repeat("é", maxRuntimeErrorDetailRunes)
	cases := []struct {
		name     string
		sent     string
		upstream string // JSON string body of event_id
		wantOK   bool
	}{
		{"nul inside upstream id does not match the stripped id", "abc", `a\u0000bc`, false},
		{"nul-only upstream id is a mismatch, not an absent id", "abc", `\u0000`, false},
		{"256-rune prefix of a longer sent id does not match", long, short, false},
		{"exact echo of an id longer than 256 runes matches", long, long, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := deliveryProbe(t, `{"accepted":1,"events":[{"event_id":"`+tc.upstream+`","status":"routed"}]}`)
			req := deliveryRequest()
			req.IdempotencyKey = tc.sent

			resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", req)
			if tc.wantOK {
				if err != nil || resp.Status != domain.LiveChatDeliveryStatusRouted {
					t.Fatalf("SubmitLiveInput() = %+v/%v, want routed", resp, err)
				}
				return
			}
			if !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
				t.Fatalf("SubmitLiveInput() = %+v/%v, want an identity mismatch failure", resp, err)
			}
		})
	}
}

func TestSubmitLiveInputDoesNotRepairProtocolStatus(t *testing.T) {
	for _, tc := range []struct{ name, status, notWant string }{
		{"not_ready with a NUL", `not_\u0000ready`, domain.LiveChatDeliveryStatusNotReady},
		{"routed with a NUL", `rou\u0000ted`, domain.LiveChatDeliveryStatusRouted},
		{"unrecognized status", `queued`, "queued"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := deliveryProbe(t, `{"accepted":1,"events":[{"event_id":"idem-1","status":"`+tc.status+`"}]}`)

			resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
			if err != nil {
				t.Fatalf("SubmitLiveInput() error = %v", err)
			}
			if resp.Status == tc.notWant || resp.Status != domain.LiveChatDeliveryStatusUnknown {
				t.Fatalf("status = %q, want unknown (retryable, never repaired into %q)", resp.Status, tc.notWant)
			}
			if !domain.IsLiveChatStatusRetryable(resp.Status) {
				t.Fatalf("status %q must stay retryable", resp.Status)
			}
		})
	}
}

func TestSubmitLiveInputKeepsRawCommentIdentity(t *testing.T) {
	client := deliveryProbe(t, `{"accepted":1,"events":[{"event_id":"idem-1","status":"routed","comment_id":"job\u0000-1"}]}`)

	resp, err := client.SubmitLiveInput(context.Background(), "ai-sess-1", deliveryRequest())
	if err != nil {
		t.Fatalf("SubmitLiveInput() error = %v", err)
	}
	if resp.AIJobID != "job\x00-1" {
		t.Fatalf("AIJobID = %q, want the raw Runtime identity (sanitized only where persisted)", resp.AIJobID)
	}
}
