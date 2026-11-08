package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

type liveCreditStub struct {
	lease    usecase.LeaseRequest
	decision usecase.LeaseDecision
	err      error
	grants   int
	grantIn  usecase.GrantInput
	liveness []time.Time
	liveID   domain.LiveCreditIdentity
	eligible bool
}

func (s *liveCreditStub) RecordLiveness(_ context.Context, id domain.LiveCreditIdentity, at time.Time) error {
	s.liveID = id
	s.liveness = append(s.liveness, at)
	return s.err
}

func (s *liveCreditStub) IssueLease(_ context.Context, r usecase.LeaseRequest) (usecase.LeaseDecision, error) {
	s.lease = r
	return s.decision, s.err
}
func (s *liveCreditStub) Grant(context.Context, string, int64, string, string, string) (int64, bool, error) {
	s.grants++
	return 5000, false, s.err
}
func (s *liveCreditStub) GrantWithBasis(_ context.Context, in usecase.GrantInput) (int64, bool, error) {
	s.grants++
	s.grantIn = in
	return 5000, false, s.err
}
func (s *liveCreditStub) Summary(context.Context, string) (usecase.LiveCreditSummary, error) {
	return usecase.LiveCreditSummary{BalanceMS: 7, Sessions: []usecase.LiveCreditSessionSummary{{BusinessSessionID: "b", StopState: "entitlement_exhausted"}}}, s.err
}

func (s *liveCreditStub) GoLiveCheck(context.Context, string) (usecase.GoLiveCheck, error) {
	return usecase.GoLiveCheck{Eligible: s.eligible, AvailableMS: 42, RequiredMS: 135000}, s.err
}

const leaseBody = `{"tenant_id":"11111111-1111-4111-8111-111111111111","business_session_id":"b","runtime_session_id":"r","generation":"g","request_key":"k"}`

func serve(h *LiveCreditHandler, path, secret, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Post("/internal/v1/live-credits/leases", h.IssueLease)
	router.Post("/internal/v1/live-credits/grants", h.Grant)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestLiveCreditInternalRoutesRefuseWithoutTheSecret(t *testing.T) {
	stub := &liveCreditStub{}
	for _, path := range []string{"/internal/v1/live-credits/leases", "/internal/v1/live-credits/grants"} {
		if rec := serve(NewLiveCreditHandler(stub, ""), path, "anything", leaseBody); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: an empty configured secret refuses every call (503), got %d", path, rec.Code)
		}
		if rec := serve(NewLiveCreditHandler(stub, "  "), path, "", leaseBody); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: a blank secret is empty, got %d", path, rec.Code)
		}
		if rec := serve(NewLiveCreditHandler(stub, "s3cret"), path, "", leaseBody); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: a missing header is refused, got %d", path, rec.Code)
		}
		if rec := serve(NewLiveCreditHandler(stub, "s3cret"), path, "wrong", leaseBody); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: a wrong secret is refused, got %d", path, rec.Code)
		}
	}
	if stub.grants != 0 || stub.lease.RequestKey != "" {
		t.Fatal("an unauthenticated call must never reach the use case")
	}
}

func TestLiveCreditLeaseRouteMapsDecisions(t *testing.T) {
	granted := &liveCreditStub{decision: usecase.LeaseDecision{Granted: true, Lease: &usecase.LiveCreditLease{LeaseID: "L1", Sequence: 4, GrantedMS: 60000, GrantedUntil: time.Date(2026, 10, 2, 3, 1, 0, 0, time.UTC)}}}
	rec := serve(NewLiveCreditHandler(granted, "s"), "/internal/v1/live-credits/leases", "s", leaseBody)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"decision":"granted"`) || !strings.Contains(rec.Body.String(), `"sequence":4`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if granted.lease.Identity.Generation != "g" || granted.lease.RequestKey != "k" {
		t.Fatalf("request mapping: %+v", granted.lease)
	}
	denied := &liveCreditStub{decision: usecase.LeaseDecision{Reason: usecase.LeaseDeniedExhausted}}
	rec = serve(NewLiveCreditHandler(denied, "s"), "/internal/v1/live-credits/leases", "s", leaseBody)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"decision":"denied"`) || !strings.Contains(rec.Body.String(), "entitlement_exhausted") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	stale := &liveCreditStub{err: usecase.ErrLiveCreditStale}
	if rec = serve(NewLiveCreditHandler(stale, "s"), "/internal/v1/live-credits/leases", "s", leaseBody); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stale_generation") {
		t.Fatalf("a stale identity is a 409 stale_generation: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(NewLiveCreditHandler(granted, "s"), "/internal/v1/live-credits/leases", "s", `{"unknown":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown fields are refused: %d", rec.Code)
	}
}

func TestLiveCreditGrantRoute(t *testing.T) {
	stub := &liveCreditStub{}
	rec := serve(NewLiveCreditHandler(stub, "s"), "/internal/v1/live-credits/grants", "s",
		`{"tenant_id":"11111111-1111-4111-8111-111111111111","amount_ms":1000,"actor_id":"ops","reason":"test","grant_key":"k"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"balance_ms":5000`) || stub.grants != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	bad := &liveCreditStub{err: usecase.ErrLiveCreditInvalid}
	if rec = serve(NewLiveCreditHandler(bad, "s"), "/internal/v1/live-credits/grants", "s", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
}

func TestLiveCreditGrantRouteCarriesTheBasis(t *testing.T) {
	stub := &liveCreditStub{}
	rec := serve(NewLiveCreditHandler(stub, "s"), "/internal/v1/live-credits/grants", "s",
		`{"tenant_id":"11111111-1111-4111-8111-111111111111","amount_ms":60000,"actor_id":"system:payment","reason":"plan purchase","grant_key":"order:o1","basis_source":"purchase","basis_ref":"o1"}`)
	if rec.Code != 200 || stub.grantIn.BasisSource != "purchase" || stub.grantIn.BasisRef != "o1" || stub.grantIn.Key != "order:o1" {
		t.Fatalf("basis must reach the use case: %d %+v", rec.Code, stub.grantIn)
	}
	// Without a basis the original test-grant behaviour is kept (the use case defaults it).
	legacy := &liveCreditStub{}
	rec = serve(NewLiveCreditHandler(legacy, "s"), "/internal/v1/live-credits/grants", "s",
		`{"tenant_id":"11111111-1111-4111-8111-111111111111","amount_ms":1000,"actor_id":"ops","reason":"test","grant_key":"k"}`)
	if rec.Code != 200 || legacy.grantIn.BasisSource != "" || legacy.grantIn.BasisRef != "" {
		t.Fatalf("legacy grant body must stay valid: %d %+v", rec.Code, legacy.grantIn)
	}
}

func TestLiveCreditSummaryIsTenantScoped(t *testing.T) {
	h := NewLiveCreditHandler(&liveCreditStub{}, "s")
	call := func(allowed []string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.Get("/api/v1/workspaces/{tenantID}/live-credits/summary", h.GetSummary)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/11111111-1111-4111-8111-111111111111/live-credits/summary", nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.TenantIDsKey, allowed))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call([]string{"someone-else"}); rec.Code != http.StatusForbidden {
		t.Fatalf("a tenant the caller does not belong to is refused: %d", rec.Code)
	}
	rec := call([]string{"11111111-1111-4111-8111-111111111111"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"unit":"ms"`) || !strings.Contains(rec.Body.String(), `"stop_reason":"entitlement_exhausted"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestLiveCreditsDisabledSummaryIsExplicitAndTenantScoped(t *testing.T) {
	call := func(allowed []string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.Get("/api/v1/workspaces/{tenantID}/live-credits/summary", LiveCreditsDisabledSummary)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/11111111-1111-4111-8111-111111111111/live-credits/summary", nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.TenantIDsKey, allowed))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call([]string{"someone-else"}); rec.Code != http.StatusForbidden {
		t.Fatalf("a foreign tenant is refused before the disabled answer: %d", rec.Code)
	}
	rec := call([]string{"11111111-1111-4111-8111-111111111111"})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "LIVE_CREDITS_DISABLED") || rec.Header().Get("Cache-Control") != "private, no-store" || !strings.Contains(rec.Body.String(), "Live minutes are not enabled.") || strings.Contains(strings.ToLower(strings.ReplaceAll(rec.Body.String(), "LIVE_CREDITS_DISABLED", "")), "credit") {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "testdata", "merchant_outcomes_v1", "error_live_credits_disabled.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if json.Unmarshal(fixture, &want) != nil || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(want, got) {
		t.Fatalf("fixture differs from the real response: %s vs %s", fixture, rec.Body)
	}
	// An outage never carries the disabled code.
	outage := httptest.NewRecorder()
	router := chi.NewRouter()
	router.Get("/api/v1/workspaces/{tenantID}/live-credits/summary", NewLiveCreditHandler(&liveCreditStub{err: errors.New("db down")}, "s").GetSummary)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/workspaces/11111111-1111-4111-8111-111111111111/live-credits/summary", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.TenantIDsKey, []string{"11111111-1111-4111-8111-111111111111"}))
	router.ServeHTTP(outage, req)
	if outage.Code < 500 || strings.Contains(outage.Body.String(), "LIVE_CREDITS_DISABLED") {
		t.Fatalf("outage must be distinguishable from disabled: %d %s", outage.Code, outage.Body)
	}
}

func TestInternalTenantSummaryRequiresTheSecretAndNeedsNoTenantMembership(t *testing.T) {
	h := NewLiveCreditHandler(&liveCreditStub{}, "s3cret")
	call := func(secret string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.Get("/internal/v1/live-credits/tenants/{tenantID}/summary", h.GetTenantSummaryInternal)
		req := httptest.NewRequest(http.MethodGet, "/internal/v1/live-credits/tenants/11111111-1111-4111-8111-111111111111/summary", nil)
		if secret != "" {
			req.Header.Set("X-Livento-Internal-Secret", secret)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no secret: %d", rec.Code)
	}
	if rec := call("wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", rec.Code)
	}
	if rec := call("s3cret"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"balance_ms":7`) {
		t.Fatalf("a valid internal call returns the summary without tenant claims: %d %s", rec.Code, rec.Body)
	}
}

func TestInternalGoLiveCheckRequiresTheSecretAndReportsEligibility(t *testing.T) {
	call := func(stub *liveCreditStub, secret string) *httptest.ResponseRecorder {
		h := NewLiveCreditHandler(stub, "s3cret")
		router := chi.NewRouter()
		router.Get("/internal/v1/live-credits/tenants/{tenantID}/go-live-check", h.GoLiveCheckInternal)
		req := httptest.NewRequest(http.MethodGet, "/internal/v1/live-credits/tenants/11111111-1111-4111-8111-111111111111/go-live-check", nil)
		if secret != "" {
			req.Header.Set("X-Livento-Internal-Secret", secret)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(&liveCreditStub{}, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no secret: %d", rec.Code)
	}
	if rec := call(&liveCreditStub{}, "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", rec.Code)
	}
	ok := call(&liveCreditStub{eligible: true}, "s3cret")
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), `"eligible":true`) || !strings.Contains(ok.Body.String(), `"data"`) {
		t.Fatalf("eligible answer: %d %s", ok.Code, ok.Body)
	}
	no := call(&liveCreditStub{eligible: false}, "s3cret")
	if no.Code != http.StatusOK || !strings.Contains(no.Body.String(), `"eligible":false`) {
		t.Fatalf("not eligible answer: %d %s", no.Code, no.Body)
	}
	if bad := call(&liveCreditStub{err: usecase.ErrLiveCreditInvalid}, "s3cret"); bad.Code == http.StatusOK {
		t.Fatalf("an invalid tenant must not read as eligible: %d %s", bad.Code, bad.Body)
	}
}
