package httpdelivery

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

const livenessBody = `{"tenant_id":"11111111-1111-4111-8111-111111111111","business_session_id":"b","runtime_session_id":"r","generation":"g","observed_at":"2026-10-03T10:00:00.123456Z"}`

func serveLiveness(h *LiveCreditHandler, secret, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Post("/internal/v1/live-credits/liveness", h.RecordLiveness)
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/live-credits/liveness", strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestLivenessRouteRefusesWithoutTheSecretAndRecordsWithIt(t *testing.T) {
	stub := &liveCreditStub{}
	if rec := serveLiveness(NewLiveCreditHandler(stub, ""), "anything", livenessBody); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("an unconfigured secret refuses every call: %d", rec.Code)
	}
	h := NewLiveCreditHandler(stub, "s3cret")
	for _, secret := range []string{"", "wrong"} {
		if rec := serveLiveness(h, secret, livenessBody); rec.Code != http.StatusUnauthorized {
			t.Fatalf("secret %q: %d", secret, rec.Code)
		}
	}
	if len(stub.liveness) != 0 {
		t.Fatal("an unauthenticated call must not reach the service")
	}
	rec := serveLiveness(h, "s3cret", livenessBody)
	if rec.Code != http.StatusOK || len(stub.liveness) != 1 {
		t.Fatalf("status = %d calls = %d", rec.Code, len(stub.liveness))
	}
	if stub.liveID.RuntimeSessionID != "r" || stub.liveID.Generation != "g" || stub.liveness[0].Year() != 2026 || stub.liveness[0].Nanosecond() != 123456000 {
		t.Fatalf("identity/time = %+v %v", stub.liveID, stub.liveness[0])
	}
	if stub.grants != 0 || stub.decision.Granted {
		t.Fatal("liveness has no ledger effect")
	}
}

func TestLivenessRouteValidatesAndMapsErrors(t *testing.T) {
	h := NewLiveCreditHandler(&liveCreditStub{}, "s3cret")
	for name, body := range map[string]string{
		"not json":     `nope`,
		"bad time":     `{"tenant_id":"t","business_session_id":"b","runtime_session_id":"r","generation":"g","observed_at":"yesterday"}`,
		"missing time": `{"tenant_id":"t","business_session_id":"b","runtime_session_id":"r","generation":"g"}`,
	} {
		if rec := serveLiveness(h, "s3cret", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", name, rec.Code)
		}
	}
	stale := NewLiveCreditHandler(&liveCreditStub{err: usecase.ErrLiveCreditStale}, "s3cret")
	rec := serveLiveness(stale, "s3cret", livenessBody)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stale_generation") {
		t.Fatalf("stale: %d %s", rec.Code, rec.Body.String())
	}
	invalid := NewLiveCreditHandler(&liveCreditStub{err: usecase.ErrLiveCreditInvalid}, "s3cret")
	if rec := serveLiveness(invalid, "s3cret", livenessBody); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid: %d", rec.Code)
	}
}
