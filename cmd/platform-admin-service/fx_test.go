package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fxProvider is a stubbed Frankfurter v2 endpoint (GET /v2/rate/{base}/{quote}).
type fxProvider struct {
	mu     sync.Mutex
	status int
	body   string
	hits   atomic.Int32
	paths  []string
}

func (p *fxProvider) set(status int, body string) {
	p.mu.Lock()
	p.status, p.body = status, body
	p.mu.Unlock()
}
func (p *fxProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.hits.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(p.status)
	_, _ = w.Write([]byte(p.body))
}

type fxResult struct {
	Base         string  `json:"base"`
	Quote        string  `json:"quote"`
	Rate         *string `json:"rate"`
	Provider     string  `json:"provider"`
	SourceURL    string  `json:"source_url"`
	ProviderDate *string `json:"provider_date"`
	ObservedAt   *string `json:"observed_at"`
	AgeSeconds   *int64  `json:"age_seconds"`
	State        string  `json:"state"`
	Reason       *string `json:"reason"`
	Purpose      string  `json:"purpose"`
	Conversions  []struct {
		AmountUSD string  `json:"amount_usd"`
		AmountVND *string `json:"amount_vnd"`
		Rounding  string  `json:"rounding"`
	} `json:"conversions"`
}

type fxHarness struct {
	t        *testing.T
	provider *fxProvider
	repo     *stubRepository
	h        *handler
	clock    time.Time
	token    string
}

func newFXHarness(t *testing.T, status int, body string) *fxHarness {
	t.Helper()
	p := &fxProvider{status: status, body: body}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	c := testConfig()
	c.FXProviderURL = srv.URL
	x := &fxHarness{t: t, provider: p, repo: &stubRepository{}, clock: time.Date(2026, 10, 15, 3, 0, 0, 0, time.UTC)}
	x.h = newHandler(c, x.repo, func() time.Time { return x.clock }, withFXTimeout(300*time.Millisecond))
	x.token = adminToken(t, c)
	return x
}

// relogin models the operator signing in again after the harness clock jumps
// past the 5-minute session: the server-side session row is in handler-clock
// time, the JWT itself in wall-clock time.
func (x *fxHarness) relogin() {
	x.t.Helper()
	token, s, err := issueSessionToken(x.h.cfg, operatorSubject, 5*time.Minute, time.Now().UTC())
	if err != nil {
		x.t.Fatal(err)
	}
	s.IssuedAt, s.ExpiresAt = x.clock, x.clock.Add(5*time.Minute)
	if err := testSessions.RegisterSession(context.Background(), s, x.clock); err != nil {
		x.t.Fatal(err)
	}
	x.token = token
}
func (x *fxHarness) get(raw string) (int, fxResult, string) {
	x.t.Helper()
	w := request(x.h, "GET", adminPrefix+"fx"+raw, x.token)
	var out fxResult
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			x.t.Fatal(err)
		}
		if out.Purpose != "reference_display_only" || out.Base != "USD" || out.Quote != "VND" || out.Provider != "frankfurter" {
			x.t.Fatalf("every FX answer is labelled reference/display only: %s", w.Body.String())
		}
	}
	return w.Code, out, w.Body.String()
}

const fxToday = `{"date":"2026-10-15","base":"USD","quote":"VND","rate":25854}`

func TestFXCurrentRateAndConversion(t *testing.T) {
	x := newFXHarness(t, 200, fxToday)
	code, out, body := x.get("?amount_usd=1.5&amount_usd=0.000001&amount_usd=100")
	if code != 200 || out.State != "available" || out.Reason != nil || out.Rate == nil || *out.Rate != "25854" || *out.ProviderDate != "2026-10-15" ||
		*out.ObservedAt != "2026-10-15T03:00:00Z" || *out.AgeSeconds != 0 || !strings.HasSuffix(out.SourceURL, "/v2/rate/USD/VND") {
		t.Fatalf("current rate: %d %s", code, body)
	}
	want := map[string]string{"1.5": "38781", "0.000001": "0", "100": "2585400"}
	if len(out.Conversions) != 3 {
		t.Fatalf("conversions: %s", body)
	}
	for _, c := range out.Conversions {
		if c.AmountVND == nil || *c.AmountVND != want[c.AmountUSD] || c.Rounding != "half_up_to_integer_vnd" {
			t.Fatalf("conversion %s: %+v", c.AmountUSD, c)
		}
	}
	if x.provider.paths[0] != "/v2/rate/USD/VND" {
		t.Fatalf("provider path %v", x.provider.paths)
	}
	if len(x.repo.audits) != 1 || x.repo.audits[0].Route != "fx" || x.repo.audits[0].Outcome != "allowed" {
		t.Fatalf("fx audit %+v", x.repo.audits)
	}
	// Cached: a second read inside the refresh interval does not call out.
	x.clock = x.clock.Add(30 * time.Minute)
	if _, out, _ := x.get(""); out.State != "available" || *out.AgeSeconds != 1800 || x.provider.hits.Load() != 1 {
		t.Fatalf("cache: hits=%d %+v", x.provider.hits.Load(), out)
	}
}

func TestFXDeterministicHalfUpRounding(t *testing.T) {
	for _, tc := range []struct{ rate, amount, want string }{
		{"25000.5", "1", "25001"}, // half-even would give 25000
		{"25001.5", "1", "25002"},
		{"25854.49", "1", "25854"},
		{"0.5", "3", "2"},
		{"25854.123456", "123456789012.123456", "3191867064600784"}, // exact product 3191867064600784.112137383936 (independently computed),
		{"2.5854e4", "2", "51708"},
	} {
		x := newFXHarness(t, 200, `{"date":"2026-10-15","base":"USD","quote":"VND","rate":`+tc.rate+`}`)
		_, out, body := x.get("?amount_usd=" + tc.amount)
		if out.State != "available" || len(out.Conversions) != 1 || out.Conversions[0].AmountVND == nil || *out.Conversions[0].AmountVND != tc.want {
			t.Fatalf("%s x %s want %s: %s", tc.rate, tc.amount, tc.want, body)
		}
	}
}

func TestFXStaleThenUnknown(t *testing.T) {
	x := newFXHarness(t, 200, fxToday)
	if _, out, _ := x.get(""); out.State != "available" {
		t.Fatal("seed")
	}
	x.provider.set(503, `{"message":"down"}`)
	x.clock = x.clock.Add(7 * time.Hour)
	_, out, body := x.get("?amount_usd=2")
	if out.State != "stale" || out.Rate == nil || *out.Rate != "25854" || *out.ObservedAt != "2026-10-15T03:00:00Z" || *out.AgeSeconds != 7*3600 ||
		out.Reason == nil || *out.Reason != "fx_observation_stale" || *out.Conversions[0].AmountVND != "51708" {
		t.Fatalf("stale must keep the true observation time and label it: %s", body)
	}
	if x.provider.hits.Load() != 2 {
		t.Fatalf("stale read must have attempted a refresh: %d", x.provider.hits.Load())
	}
	// Failure backoff: no provider storm while it is down.
	x.clock = x.clock.Add(30 * time.Second)
	x.get("")
	if x.provider.hits.Load() != 2 {
		t.Fatalf("refresh backoff: %d", x.provider.hits.Load())
	}
	x.clock = x.clock.Add(8 * 24 * time.Hour)
	x.relogin()
	_, out, body = x.get("?amount_usd=2")
	if out.State != "unknown" || out.Rate != nil || out.ObservedAt != nil || out.ProviderDate != nil || out.AgeSeconds != nil ||
		*out.Reason != "fx_observation_expired" || out.Conversions[0].AmountVND != nil {
		t.Fatalf("an observation older than the stale window is unknown, never a value: %s", body)
	}
	// Provider date lag alone also makes a fresh fetch stale, never available.
	y := newFXHarness(t, 200, `{"date":"2026-10-05","base":"USD","quote":"VND","rate":25854}`)
	if _, out, body := y.get(""); out.State != "stale" || *out.ProviderDate != "2026-10-05" {
		t.Fatalf("old provider date: %s", body)
	}
}

func TestFXProviderUnavailableIsUnknown(t *testing.T) {
	for name, status := range map[string]int{"5xx": 500, "4xx": 422, "redirect": 302} {
		t.Run(name, func(t *testing.T) {
			x := newFXHarness(t, status, `{"date":"2026-10-15","base":"USD","quote":"VND","rate":25854}`)
			code, out, body := x.get("?amount_usd=1")
			if code != 200 || out.State != "unknown" || out.Rate != nil || *out.Reason != "fx_provider_unavailable" || out.Conversions[0].AmountVND != nil {
				t.Fatalf("%s", body)
			}
		})
	}
	// Timeout is bounded and never blocks the response for long.
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	defer srv.Close()
	defer close(hang)
	c := testConfig()
	c.FXProviderURL = srv.URL
	h := newHandler(c, &stubRepository{}, time.Now, withFXTimeout(200*time.Millisecond))
	start := time.Now()
	w := request(h, "GET", adminPrefix+"fx", adminToken(t, c))
	if time.Since(start) > 2*time.Second || w.Code != 200 || !strings.Contains(w.Body.String(), `"fx_provider_unavailable"`) {
		t.Fatalf("timeout: %v %d %s", time.Since(start), w.Code, w.Body.String())
	}
}

func TestFXMalformedRejected(t *testing.T) {
	for name, body := range map[string]string{
		"not-json":       `<html>`,
		"string-rate":    `{"date":"2026-10-15","base":"USD","quote":"VND","rate":"abc"}`,
		"missing-rate":   `{"date":"2026-10-15","base":"USD","quote":"VND"}`,
		"zero":           `{"date":"2026-10-15","base":"USD","quote":"VND","rate":0}`,
		"negative":       `{"date":"2026-10-15","base":"USD","quote":"VND","rate":-25854}`,
		"huge-exponent":  `{"date":"2026-10-15","base":"USD","quote":"VND","rate":1e400}`,
		"wrong-base":     `{"date":"2026-10-15","base":"EUR","quote":"VND","rate":25854}`,
		"wrong-quote":    `{"date":"2026-10-15","base":"USD","quote":"USD","rate":1}`,
		"bad-date":       `{"date":"15/10/2026","base":"USD","quote":"VND","rate":25854}`,
		"missing-date":   `{"base":"USD","quote":"VND","rate":25854}`,
		"future-dated":   `{"date":"2026-10-17","base":"USD","quote":"VND","rate":25854}`,
		"array":          `[{"date":"2026-10-15","base":"USD","quote":"VND","rate":25854}]`,
		"oversized":      `{"date":"2026-10-15","base":"USD","quote":"VND","rate":25854,"pad":"` + strings.Repeat("x", 70000) + `"}`,
		"trailing-value": `{"date":"2026-10-15","base":"USD","quote":"VND","rate":25854}{"rate":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			x := newFXHarness(t, 200, body)
			_, out, raw := x.get("?amount_usd=1")
			if out.State != "unknown" || out.Rate != nil || out.Reason == nil || *out.Reason != "fx_provider_invalid_response" || out.Conversions[0].AmountVND != nil {
				t.Fatalf("%s", raw)
			}
		})
	}
	// A malformed refresh never replaces a good cached observation.
	x := newFXHarness(t, 200, fxToday)
	x.get("")
	x.provider.set(200, `{"date":"2026-10-15","base":"USD","quote":"VND","rate":-1}`)
	x.clock = x.clock.Add(2 * time.Hour)
	if _, out, raw := x.get(""); out.State != "available" || *out.Rate != "25854" || *out.ObservedAt != "2026-10-15T03:00:00Z" {
		t.Fatalf("bad refresh must keep the last good observation: %s", raw)
	}
}

func TestFXNotConfiguredIsUnknown(t *testing.T) {
	c := testConfig()
	repo := &stubRepository{}
	h := newHandler(c, repo, time.Now)
	w := request(h, "GET", adminPrefix+"fx?amount_usd=5", adminToken(t, c))
	var out fxResult
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.State != "unknown" || out.Rate != nil || *out.Reason != "fx_provider_not_configured" || out.SourceURL != "" || out.Conversions[0].AmountVND != nil {
		t.Fatalf("absent provider: %d %s", w.Code, w.Body.String())
	}
}

func TestFXQueryBoundsAndAuditBeforeFetch(t *testing.T) {
	for _, raw := range []string{"?amount_usd=-1", "?amount_usd=1e3", "?amount_usd=1.1234567", "?amount_usd=1234567890123", "?amount_usd=", "?base=EUR", "?amount_usd=1&x=1", "?" + strings.Repeat("amount_usd=1&", 21)} {
		x := newFXHarness(t, 200, fxToday)
		if code, _, body := x.get(raw); code != 400 || !strings.Contains(body, "PLATFORM_ADMIN_INVALID_QUERY") || x.provider.hits.Load() != 0 {
			t.Fatalf("%s: %d %s", raw, code, body)
		}
		if a := x.repo.audits[len(x.repo.audits)-1]; a.Route != "fx" || a.Outcome != "invalid_request" {
			t.Fatalf("invalid fx query audit %+v", a)
		}
	}
	x := newFXHarness(t, 200, fxToday)
	x.repo.auditErr = errors.New("audit down")
	if code, _, _ := x.get(""); code != 503 || x.provider.hits.Load() != 0 {
		t.Fatalf("no provider call before a durable audit: %d hits=%d", code, x.provider.hits.Load())
	}
}

func TestFXProviderURLValidation(t *testing.T) {
	for _, tc := range []struct {
		raw        string
		production bool
		ok         bool
	}{
		{"https://api.frankfurter.dev", true, true},
		{"https://api.frankfurter.dev/", false, true},
		{"http://127.0.0.1:8080", false, true},
		{"http://127.0.0.1:8080", true, false},
		{"http://api.frankfurter.dev", false, false},
		{"https://user:pass@api.frankfurter.dev", false, false},
		{"https://api.frankfurter.dev/v2?x=1", false, false},
		{"ftp://api.frankfurter.dev", false, false},
		{"not a url", false, false},
	} {
		if _, err := normalizeFXProviderURL(tc.raw, tc.production); (err == nil) != tc.ok {
			t.Fatalf("%s production=%v: %v", tc.raw, tc.production, err)
		}
	}
	c := testConfig()
	c.FXProviderURL = "http://example.test"
	if c.validate() == nil {
		t.Fatal("invalid FX provider must be rejected at startup")
	}
}
