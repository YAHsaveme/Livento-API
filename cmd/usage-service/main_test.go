package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	usageconfig "github.com/livento/livento/cmd/usage-service/internal/config"
)

// P0-FB-018 ships disabled: with no environment nothing is enabled and no Live Credit route exists.
func TestLiveCreditIsDisabledByDefault(t *testing.T) {
	for _, key := range []string{"LIVE_CREDIT_ENABLED", "LIVE_CREDIT_BILLING_START_ENABLED", "LIVE_CREDIT_INTERNAL_SECRET"} {
		t.Setenv(key, "")
	}
	cfg := usageconfig.Load()
	if cfg.LiveCreditEnabled || cfg.LiveCreditBillingStartEnabled || cfg.LiveCreditInternalSecret != "" {
		t.Fatalf("Live Credit must default off: %+v", cfg)
	}
	if cfg.LiveCreditClosingReserveMS != 120000 {
		t.Fatalf("closing reserve default (confirmed by Anh 2026-10-03): %d", cfg.LiveCreditClosingReserveMS)
	}
	router := buildRouter(cfg, nil, nil, nil)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/internal/v1/live-credits/leases"},
		{http.MethodPost, "/internal/v1/live-credits/grants"},
		{http.MethodGet, "/api/v1/workspaces/11111111-1111-4111-8111-111111111111/live-credits/summary"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(route.method, route.path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s must not be mounted while disabled, got %d", route.method, route.path, rec.Code)
		}
	}
}

// The wired routes against a real database (skipped unless the 018 suite variables are set).
func TestLiveCreditRoutesEndToEnd(t *testing.T) {
	appURL, adminURL := os.Getenv("LIVENTO_018_TEST_APP_DATABASE_URL"), os.Getenv("LIVENTO_018_TEST_DATABASE_URL")
	if appURL == "" || adminURL == "" {
		t.Skip("set LIVENTO_018_TEST_DATABASE_URL and LIVENTO_018_TEST_APP_DATABASE_URL")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	super, err := pgxpool.New(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	var role string
	if err := app.QueryRow(ctx, `SELECT current_user`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{
		`GRANT SELECT, INSERT, UPDATE ON live_credit_lot_accounts,live_credit_lots,live_credit_lot_sessions TO ` + role,
		`GRANT SELECT, INSERT, DELETE ON live_credit_lot_allocations, live_credit_lot_allocation_segments TO ` + role,
		`GRANT SELECT, INSERT ON live_credit_evidence_intake, live_credit_ledger_entries, live_credit_health_observations TO ` + role,
		`GRANT SELECT, INSERT, UPDATE ON live_credit_session_meters, live_credit_leases TO ` + role,
		`GRANT EXECUTE ON FUNCTION live_credit_pending_evidence_v1(integer), live_credit_bind_v1(text), live_credit_open_meters_v1(integer) TO ` + role,
		`GRANT EXECUTE ON FUNCTION live_credit_defer_evidence_v1(uuid) TO ` + role,
		`GRANT SELECT ON p0_media_evidence_v1, p0_media_sessions, p0_media_health_intervals TO ` + role,
	} {
		if _, err := super.Exec(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	tenant, owner, host, config, stream, gen := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), "g-http"
	for _, q := range [][]any{
		{`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, owner, owner + "@018.test"},
		{`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-" + tenant, owner},
		{`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'h')`, host, tenant},
		{`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant},
		{`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		  VALUES ($1, $2, $3, $4, 't', 'a', 'live', now(), now() + interval '1 hour', 'merchant_preparation_required')`, stream, tenant, host, config},
		{`INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
		  VALUES ($1, $2, $3, $4, $5, $6, repeat('a', 64), 'active', jsonb_build_object('execution_generation', $7::text))`, tenant, stream, host, config, "rt-" + stream, "k-" + stream, gen},
	} {
		if _, err := super.Exec(ctx, q[0].(string), q[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	cfg := usageconfig.Load()
	cfg.LiveCreditEnabled, cfg.LiveCreditInternalSecret = true, "route-secret"
	cfg.LiveCreditPollInterval = time.Hour
	handler := startLiveCredit(ctx, cfg, app, slog.Default())
	if handler == nil {
		t.Fatal("enabled Live Credit must build its handler")
	}
	router := buildRouter(cfg, nil, nil, handler)
	post := func(path, secret, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-Livento-Internal-Secret", secret)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	leaseBody := `{"tenant_id":"` + tenant + `","business_session_id":"` + stream + `","runtime_session_id":"rt-` + stream + `","generation":"` + gen + `","request_key":"http-1"}`
	if rec := post("/internal/v1/live-credits/leases", "wrong", leaseBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", rec.Code)
	}
	if rec := post("/internal/v1/live-credits/leases", "route-secret", leaseBody); rec.Code != 200 || !strings.Contains(rec.Body.String(), "entitlement_exhausted") {
		t.Fatalf("no entitlement yet: %d %s", rec.Code, rec.Body)
	}
	grant := `{"tenant_id":"` + tenant + `","amount_ms":500000,"actor_id":"ops:test","reason":"http test","grant_key":"http-g"}`
	if rec := post("/internal/v1/live-credits/grants", "route-secret", grant); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"balance_ms":500000`) {
		t.Fatalf("grant: %d %s", rec.Code, rec.Body)
	}
	leaseBody = strings.Replace(leaseBody, "http-1", "http-2", 1)
	if rec := post("/internal/v1/live-credits/leases", "route-secret", leaseBody); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"decision":"granted"`) {
		t.Fatalf("lease: %d %s", rec.Code, rec.Body)
	}
	stale := strings.Replace(leaseBody, gen, "other-gen", 1)
	if rec := post("/internal/v1/live-credits/leases", "route-secret", stale); rec.Code != http.StatusConflict {
		t.Fatalf("stale: %d %s", rec.Code, rec.Body)
	}
}

// P0-FB-021 A3: the explicit disabled summary route exists only with LIVENTO_MERCHANT_OUTCOMES_ENABLED, and only
// behind authentication. Without the flag the pre-021 behaviour (no route, 404) is unchanged.
func TestLiveCreditSummaryDisabledRouteOnlyWithMerchantOutcomesFlag(t *testing.T) {
	t.Setenv("LIVE_CREDIT_ENABLED", "")
	t.Setenv("JWT_SECRET", "unit-test-secret")
	path := "/api/v1/workspaces/11111111-1111-4111-8111-111111111111/live-credits/summary"
	t.Setenv("LIVENTO_MERCHANT_OUTCOMES_ENABLED", "")
	rec := httptest.NewRecorder()
	buildRouter(usageconfig.Load(), nil, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("flag off must keep the old 404: %d", rec.Code)
	}
	t.Setenv("LIVENTO_MERCHANT_OUTCOMES_ENABLED", "true")
	rec = httptest.NewRecorder()
	buildRouter(usageconfig.Load(), nil, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("flag on: the route is mounted behind authentication: %d", rec.Code)
	}
}
