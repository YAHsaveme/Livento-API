package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

const operatorSubject = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const merchantSubject = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

func testConfig() adminConfig {
	return adminConfig{Enabled: true, Secret: strings.Repeat("A", 48), Issuer: "livento-platform-admin", Audience: "livento-platform-admin-api", Scope: "local", Subjects: map[string]bool{operatorSubject: true}, ReadDSN: "reader-test", AuditDSN: "audit-test",
		MerchantJWT: config.JWTConfig{Secret: strings.Repeat("M", 48), Issuer: "livento-auth", Audience: "livento-api", RequireTokenType: true}}
}
func adminToken(t *testing.T, c adminConfig) string {
	t.Helper()
	s, e := issueToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func merchantToken(t *testing.T, c adminConfig, role string) string {
	t.Helper()
	now := time.Now()
	s, e := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: merchantSubject, Issuer: c.MerchantJWT.Issuer, Audience: jwt.ClaimStrings{c.MerchantJWT.Audience}, IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour))}, UserID: merchantSubject, TokenType: "access", Role: role, TenantID: "10000000-0000-4000-8000-000000000001"}).SignedString([]byte(c.MerchantJWT.Secret))
	if e != nil {
		t.Fatal(e)
	}
	return s
}

type stubRepository struct {
	mu                  sync.Mutex
	reads               int
	audits              []auditRecord
	auditErr, errorRead error
}

func (s *stubRepository) Dashboard(_ context.Context, q query, scope string, now time.Time) (dashboard, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return dashboard{GeneratedAt: now, Scope: scope, Window: window{q.From, q.To}, Metrics: []metric{}, Merchants: merchantPage{Items: []merchant{}, Limit: q.Limit, Offset: q.Offset}}, s.errorRead
}
func (s *stubRepository) Audit(_ context.Context, a auditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.audits = append(s.audits, a)
	return s.auditErr
}
func request(h http.Handler, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestPlatformAdminFlagOffIsInert(t *testing.T) {
	c := testConfig()
	c.Enabled = false
	c.ReadDSN = "postgres://invalid/unreachable"
	c.AuditDSN = c.ReadDSN
	repo, closePools, err := initialize(context.Background(), c)
	if err != nil || repo != nil || closePools == nil {
		t.Fatalf("off startup opened dependencies: %v", err)
	}
	closePools()
	store := &stubRepository{}
	h := newHandler(c, store, time.Now)
	for _, path := range []string{adminPrefix + "dashboard", adminPrefix + "unknown", adminPrefix + "internal/list"} {
		if w := request(h, "GET", path, adminToken(t, c)); w.Code != 404 {
			t.Fatalf("off route:%d", w.Code)
		}
	}
	if store.reads != 0 || len(store.audits) != 0 {
		t.Fatal("flag off accessed dependencies")
	}
}
func TestPlatformAdminIdentityIsolation(t *testing.T) {
	c := testConfig()
	store := &stubRepository{}
	h := newHandler(c, store, time.Now)
	for _, role := range []string{"owner", "admin", "content", "operator", "moderator", "viewer", "member", "platform_admin"} {
		for _, route := range []string{"dashboard", "unknown", "internal/list"} {
			if w := request(h, "GET", adminPrefix+route, merchantToken(t, c, role)); w.Code != 403 {
				t.Fatalf("merchant %s %s: %d", role, route, w.Code)
			}
		}
	}
	if store.reads != 0 {
		t.Fatal("merchant read crossed tenant boundary")
	}
	w := request(h, "GET", adminPrefix+"dashboard", adminToken(t, c))
	if w.Code != 200 {
		t.Fatalf("admin: %d %s", w.Code, w.Body.String())
	}
	var entered bool
	merchantHandler := middleware.Auth(c.MerchantJWT)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { entered = true }))
	w = request(merchantHandler, "POST", "/api/v1/workspaces/x/streams", adminToken(t, c))
	if entered || w.Code == 200 {
		t.Fatal("admin JWT entered merchant write route")
	}
	// Defense in depth also catches platform role claims signed with the merchant
	// key when legacy RequireTokenType=false is in effect.
	c.MerchantJWT.RequireTokenType = false
	merchantHandler = middleware.Auth(c.MerchantJWT)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { entered = true }))
	if w = request(merchantHandler, "POST", "/merchant/write", merchantToken(t, c, "platform_admin")); w.Code != 403 || entered {
		t.Fatal("platform role entered legacy merchant route")
	}
	if w = request(h, "POST", adminPrefix+"dashboard", adminToken(t, c)); w.Code != 404 {
		t.Fatal("admin write path present")
	}
}
func TestPlatformAdminClaimsAuditAndFailClosed(t *testing.T) {
	c := testConfig()
	store := &stubRepository{}
	h := newHandler(c, store, time.Now)
	for _, token := range []string{"", "forged.token.subject"} {
		w := request(h, "GET", adminPrefix+"dashboard?secret=bad", token)
		if w.Code != 401 {
			t.Fatalf("unsigned %d", w.Code)
		}
		if store.audits[len(store.audits)-1].Subject != "" {
			t.Fatal("unverified identity audited")
		}
	}
	for _, mutate := range []func(*middleware.Claims){
		func(c *middleware.Claims) { c.Subject = merchantSubject; c.UserID = merchantSubject },
		func(c *middleware.Claims) { c.TokenType = "access" }, func(c *middleware.Claims) { c.Role = "owner" },
		func(c *middleware.Claims) { c.TenantID = "10000000-0000-4000-8000-000000000001" },
		func(c *middleware.Claims) { c.ExpiresAt = jwt.NewNumericDate(c.IssuedAt.Add(time.Hour)) },
	} {
		claims, e := parseToken(adminToken(t, c), config.JWTConfig{Secret: c.Secret, Issuer: c.Issuer, Audience: c.Audience})
		if e != nil {
			t.Fatal(e)
		}
		mutate(claims)
		token, e := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(c.Secret))
		if e != nil {
			t.Fatal(e)
		}
		if w := request(h, "GET", adminPrefix+"dashboard", token); w.Code != 403 {
			t.Fatalf("bad admin claims %d", w.Code)
		}
	}
	if store.reads != 0 {
		t.Fatal("bad claims reached reads")
	}
	store.auditErr = errors.New("audit database failed")
	if w := request(h, "GET", adminPrefix+"dashboard", adminToken(t, c)); w.Code != 503 || strings.Contains(w.Body.String(), "database failed") {
		t.Fatal("audit failure not safely closed")
	}
	if store.reads != 0 {
		t.Fatal("read happened before audit persisted")
	}
	store.auditErr = nil
	store.errorRead = errors.New("postgres://secret@host provider.url.invalid")
	if w := request(h, "GET", adminPrefix+"dashboard", adminToken(t, c)); w.Code != 503 || strings.Contains(w.Body.String(), "secret@") {
		t.Fatal("database errors leaked")
	}
}
func TestPlatformAdminBoundedQueriesAndRate(t *testing.T) {
	now := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	for _, s := range []string{"limit=0", "limit=101", "offset=-1", "offset=10001", "limit=1&limit=2", "from=bad", "from=2026-08-01T00%3A00%3A00Z", "to=2026-10-06T00%3A02%3A00Z", "tenant=forged", "from=", "limit=+2"} {
		v, e := url.ParseQuery(s)
		if e != nil {
			continue
		}
		if _, e := parseQuery(v, now); e == nil {
			t.Fatalf("accepted unbounded query %s", s)
		}
	}
	q, e := parseQuery(url.Values{"to": []string{now.Add(30 * time.Second).Format(time.RFC3339)}}, now)
	if e != nil || q.To.Sub(q.From) != 24*time.Hour {
		t.Fatal("reasonable browser clock skew rejected")
	}
	c := testConfig()
	store := &stubRepository{}
	h := newHandler(c, store, func() time.Time { return now })
	token := adminToken(t, c)
	for i := 0; i < 30; i++ {
		if w := request(h, "GET", adminPrefix+"dashboard", token); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if w := request(h, "GET", adminPrefix+"dashboard", token); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("rate limit missing")
	}
	if len(h.rates) != 1 || store.reads != 30 || store.audits[len(store.audits)-1].Outcome != "rate_limited" {
		t.Fatal("rate map/audit invariants failed")
	}
}
func TestPlatformAdminOperatorCLIAndConfiguration(t *testing.T) {
	c := testConfig()
	if e := c.validate(); e != nil {
		t.Fatal(e)
	}
	for _, ttl := range []time.Duration{0, -time.Second, 16 * time.Minute} {
		if _, e := issueToken(c, operatorSubject, ttl, time.Now()); e == nil {
			t.Fatal("invalid token lifetime accepted")
		}
	}
	if _, e := issueToken(c, merchantSubject, time.Minute, time.Now()); e == nil {
		t.Fatal("nonallowlisted token issued")
	}
	c.Scope = ""
	if e := c.validate(); e == nil {
		t.Fatal("measurement scope guessed")
	}
	c = testConfig()
	c.Secret = c.MerchantJWT.Secret
	if e := c.validate(); e == nil {
		t.Fatal("shared key accepted")
	}
}

func TestPlatformAdminCostInputs(t *testing.T) {
	c := testConfig()
	c.CostInputs = map[string]string{"lemonslice_over_cap": "0", "llm": "0.0125", "gpu": ""}
	if e := c.validate(); e != nil {
		t.Fatal(e)
	}
	got := c.costInputs()
	want := []struct {
		p, a, r string
		v       *float64
	}{{"lemonslice_over_cap", "available", "operator_configured_estimate_not_observed_spend", new(float64)}, {"llm", "available", "operator_configured_estimate_not_observed_spend", nil}, {"gpu", "unknown", "cost_input_not_configured", nil}, {"livekit", "unknown", "cost_input_not_configured", nil}}
	if len(got) != 4 {
		t.Fatal("exactly four entries required")
	}
	for i, w := range want {
		g := got[i]
		if g.Provider != w.p || g.Availability != w.a || g.Reason != w.r || g.Unit != "USD/minute" || g.Provenance != "configured_estimate" || (g.Availability == "unknown") != (g.Value == nil) {
			t.Fatalf("entry %d: %+v", i, g)
		}
	}
	if *got[0].Value != 0 || *got[1].Value != 0.0125 {
		t.Fatal("supplied values wrong")
	}
	for _, bad := range []string{"-1", "NaN", "Inf", "+Inf", "abc", "1e999"} {
		c.CostInputs = map[string]string{"gpu": bad}
		if c.validate() == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	c = testConfig()
	c.CostInputs = map[string]string{"llm": "0.5"}
	w := request(newHandler(c, &stubRepository{}, time.Now), "GET", adminPrefix+"dashboard", adminToken(t, c))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"cost_inputs":[{"provider":"lemonslice_over_cap","availability":"unknown","value":null`) {
		t.Fatalf("handler cost_inputs: %s", w.Body.String())
	}
}

func auditedEvents(s *stubRepository, outcome string) (rows, events int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.audits {
		if outcome == "" || a.Outcome == outcome {
			rows++
			if a.Count > 0 {
				events += a.Count
			} else {
				events++
			}
		}
	}
	return
}
func floodRequest(h http.Handler, remote, token string) int {
	r := httptest.NewRequest("GET", adminPrefix+"dashboard", nil)
	r.RemoteAddr = remote
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}
func TestPlatformAdminAnonymousFloodIsBoundedAndAdminStillReads(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	clock := now
	store := &stubRepository{}
	h := newHandler(c, store, func() time.Time { return clock })
	for i := 0; i < 1000; i++ { // 1000 distinct sources, one second
		if code := floodRequest(h, "198.51.100."+strconv.Itoa(i%250)+":"+strconv.Itoa(1000+i), ""); code != 401 {
			t.Fatalf("anonymous: %d", code)
		}
	}
	if rows, _ := auditedEvents(store, "denied"); rows > 100 { // must stay far below the 1000 requests (and below pool/table growth)
		t.Fatalf("anonymous flood wrote %d rows", rows)
	}
	if code := floodRequest(h, "203.0.113.9:1", adminToken(t, c)); code != 200 || store.reads != 1 {
		t.Fatalf("admin read failed during flood: %d", code)
	}
	// One source cannot consume the whole global budget.
	clock = now.Add(2 * time.Second)
	before, _ := auditedEvents(store, "denied")
	for i := 0; i < 500; i++ {
		floodRequest(h, "192.0.2.77:"+strconv.Itoa(i), "")
	}
	if after, _ := auditedEvents(store, "denied"); after-before > 30 {
		t.Fatalf("one source wrote %d rows", after-before)
	}
	// Suppressed events are evidenced by one summary row per window; nothing is lost.
	if rows, _ := auditedEvents(store, "denied_summary"); rows != 0 {
		t.Fatal("summary before window elapsed")
	}
	clock = now.Add(2*time.Second + denySummaryWindow)
	floodRequest(h, "192.0.2.78:1", "")
	rows, summarized := auditedEvents(store, "denied_summary")
	denied, _ := auditedEvents(store, "denied")
	if rows != 1 || denied+summarized != 1501 {
		t.Fatalf("expected one summary and 1501 evidenced events, rows=%d denied=%d summarized=%d", rows, denied, summarized)
	}
}
func TestPlatformAdminDeniedAuditSharesNoConnectionsWithAdminReads(t *testing.T) {
	c := testConfig()
	store := &stubRepository{}
	h := newHandler(c, store, time.Now)
	if cap(h.denySem) < 1 || cap(h.denySem) > 3 { // audit pool has 4 connections; at least one stays reserved
		t.Fatalf("denied-audit concurrency %d", cap(h.denySem))
	}
	for i := 0; i < cap(h.denySem); i++ {
		h.denySem <- struct{}{} // denied-audit writers are saturated
	}
	if code := floodRequest(h, "198.51.100.1:1", ""); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
	if rows, _ := auditedEvents(store, ""); rows != 0 {
		t.Fatal("denied audit bypassed the concurrency bound")
	}
	if code := floodRequest(h, "203.0.113.9:1", adminToken(t, c)); code != 200 {
		t.Fatalf("admin read blocked by denied-audit saturation: %d", code)
	}
}
