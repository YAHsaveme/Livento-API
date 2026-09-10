package middleware

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAIHMACSignatureAcceptsValidSignatureAndPreservesBody(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	secret := "test-secret"
	body := []byte(`{"event_id":"evt-1","tenant_id":"tenant-1"}`)
	timestamp := "1781863200"

	var gotBody string
	var gotVerification AIHMACVerification
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body in handler: %v", err)
		}
		gotBody = string(payload)
		var ok bool
		gotVerification, ok = GetAIHMACVerification(r.Context())
		if !ok {
			t.Fatal("missing verification context")
		}
		w.WriteHeader(http.StatusAccepted)
	})

	req := httptest.NewRequest(http.MethodPost, "/webhooks/ai/events", strings.NewReader(string(body)))
	req.Header.Set(AIHMACTimestampHeader, timestamp)
	req.Header.Set(AIHMACSignatureHeader, signAIHMACForTest(secret, timestamp, body))
	req.Header.Set(AIHMACEventIDHeader, "evt-1")
	rec := httptest.NewRecorder()

	AIHMACSignature(AIHMACSignatureOptions{
		Secret:             secret,
		RequireSignature:   true,
		TimestampTolerance: 5 * time.Minute,
		Clock:              func() time.Time { return now },
	})(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusAccepted)
	}
	if gotBody != string(body) {
		t.Fatalf("handler body = %q, want %q", gotBody, body)
	}
	if !gotVerification.Verified || gotVerification.EventID != "evt-1" || gotVerification.PayloadSHA256 == "" {
		t.Fatalf("verification = %#v, want verified context", gotVerification)
	}
}

func TestAIHMACSignatureRejectsInvalidSignature(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/ai/events", strings.NewReader(`{"event_id":"evt-1"}`))
	req.Header.Set(AIHMACTimestampHeader, "1781863200")
	req.Header.Set(AIHMACSignatureHeader, "deadbeef")
	rec := httptest.NewRecorder()

	AIHMACSignature(AIHMACSignatureOptions{
		Secret:             "test-secret",
		RequireSignature:   true,
		TimestampTolerance: 5 * time.Minute,
		Clock:              func() time.Time { return now },
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestAIHMACSignatureRejectsStaleTimestamp(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	secret := "test-secret"
	body := []byte(`{"event_id":"evt-1"}`)
	timestamp := "1781862600"
	req := httptest.NewRequest(http.MethodPost, "/webhooks/ai/events", strings.NewReader(string(body)))
	req.Header.Set(AIHMACTimestampHeader, timestamp)
	req.Header.Set(AIHMACSignatureHeader, signAIHMACForTest(secret, timestamp, body))
	rec := httptest.NewRecorder()

	AIHMACSignature(AIHMACSignatureOptions{
		Secret:             secret,
		RequireSignature:   true,
		TimestampTolerance: 5 * time.Minute,
		Clock:              func() time.Time { return now },
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestAIHMACSignatureRejectsOversizedBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/ai/events", strings.NewReader("too-large"))
	rec := httptest.NewRecorder()

	AIHMACSignature(AIHMACSignatureOptions{
		Secret:       "test-secret",
		MaxBodyBytes: 3,
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not be called")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestAIHMACSignatureAllowsUnsignedWhenNotRequiredAndSecretMissing(t *testing.T) {
	var verification AIHMACVerification
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ok bool
		verification, ok = GetAIHMACVerification(r.Context())
		if !ok {
			t.Fatal("missing verification context")
		}
		w.WriteHeader(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodPost, "/webhooks/ai/events", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()

	AIHMACSignature(AIHMACSignatureOptions{})(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if verification.Verified || !verification.AllowedUnsigned {
		t.Fatalf("verification = %#v, want unsigned development bypass", verification)
	}
}

func signAIHMACForTest(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
