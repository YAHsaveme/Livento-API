package main

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFoundationsQualityCatalogWithoutAnalytics(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	repo := &stubRepository{}
	h := newHandler(c, repo, func() time.Time { return now })
	w := request(h, http.MethodGet, adminPrefix+"data-quality", adminToken(t, c))
	if w.Code != 200 {
		t.Fatalf("missing producer must still expose blocked cards: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		ObservedAt time.Time `json:"observed_at"`
		Catalog    []struct {
			ID           string   `json:"id"`
			Availability string   `json:"availability"`
			Value        *float64 `json:"value"`
			Reason       string   `json:"reason"`
			ProducerGap  string   `json:"producer_gap"`
			BlockedCards []string `json:"blocked_cards"`
		} `json:"metric_catalog"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.ObservedAt.Equal(now) || len(out.Catalog) < 25 {
		t.Fatalf("incomplete quality contract: %s", w.Body.String())
	}
	seen := map[string]bool{}
	for _, m := range out.Catalog {
		if seen[m.ID] || m.Reason == "" {
			t.Fatalf("invalid catalog entry: %+v", m)
		}
		seen[m.ID] = true
		if m.Availability != "available" && (m.Value != nil || m.ProducerGap == "" || len(m.BlockedCards) == 0) {
			t.Fatalf("missing evidence fabricated or unactionable: %+v", m)
		}
	}
	for _, id := range []string{"successful_sessions_count", "failed_sessions_count", "ai_live_hours_per_shop_week", "time_to_first_live_ms", "comment_answer_correctness_rate", "shops_live_week4", "trial_paid_status", "provider_cost_per_live_minute", "sean_ellis_score", "voice_score", "request_volume", "request_error_rate", "request_latency_p95_ms", "website_acquisition", "studio_active_shops", "livestream_concurrency"} {
		if !seen[id] {
			t.Errorf("missing %s", id)
		}
	}
	if len(repo.audits) != 2 || repo.audits[0].Outcome != "allowed" || repo.audits[1].Outcome != "unavailable" {
		t.Fatalf("audit=%+v", repo.audits)
	}
}

func foundationByID(t *testing.T, out foundationQualityReport, id string) foundationMetric {
	t.Helper()
	for _, m := range out.MetricCatalog {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("missing metric %s", id)
	return foundationMetric{}
}

func TestFoundationsCatalogRejectsInvalidQualityValues(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	q := analyticsBrowserQuery{From: now.Add(-time.Hour), To: now, Bucket: "day"}
	h := newHandler(testConfig(), &stubRepository{}, func() time.Time { return now })
	for _, tc := range []struct {
		name, status string
		value        float64
	}{{"unknown with value", "unknown", 50}, {"coverage over 100", "available", 101}, {"negative", "available", -1}, {"infinite", "available", math.Inf(1)}, {"nan", "available", math.NaN()}} {
		t.Run(tc.name, func(t *testing.T) {
			out := h.foundationQuality(AnalyticsDataQualityReport{Website: AnalyticsQualitySurface{GeoCoverage: AnalyticsMetric{Availability: tc.status, Value: &tc.value}}}, q, now, true)
			m := foundationByID(t, out, "website_geo_coverage")
			if m.Value != nil || m.Availability != "unknown" || m.Reason == nil || *m.Reason != "invalid_numeric_source_evidence" {
				t.Fatalf("invalid evidence escaped into catalog: %+v", m)
			}
		})
	}
}

func TestFoundationsConfiguredRatesNeverBecomeActualLiveCost(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	q := analyticsBrowserQuery{From: now.Add(-time.Hour), To: now}
	for _, tc := range []struct {
		name      string
		inputs    map[string]string
		available bool
	}{
		{"absent", nil, false},
		{"partial", map[string]string{"llm": "0.1"}, false},
		{"complete zero", map[string]string{"llm": "0", "gpu": "0", "livekit": "0", "lemonslice_over_cap": "0"}, true},
		{"complete", map[string]string{"llm": "0.1", "gpu": "0.2", "livekit": "0.3", "lemonslice_over_cap": "0.4"}, true},
		{"invalid", map[string]string{"llm": "NaN", "gpu": "0", "livekit": "0", "lemonslice_over_cap": "0"}, false},
		{"overflow", map[string]string{"llm": "1e308", "gpu": "1e308", "livekit": "0", "lemonslice_over_cap": "0"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.CostInputs = tc.inputs
			out := newHandler(cfg, &stubRepository{}, func() time.Time { return now }).foundationQuality(AnalyticsDataQualityReport{}, q, now, false)
			m := foundationByID(t, out, "configured_provider_rate_per_minute")
			if (m.Value != nil) != tc.available || m.MeasurementKind != "configured_estimate" || len(m.Inputs) != 4 {
				t.Fatalf("configured inputs misrepresented: %+v", m)
			}
			actual := foundationByID(t, out, "provider_cost_per_live_minute")
			if actual.Value != nil || actual.Availability != "unsupported" {
				t.Fatalf("configured rates became actual spend: %+v", actual)
			}
			if _, err := json.Marshal(out); err != nil {
				t.Fatalf("nonfinite response: %v", err)
			}
		})
	}
}

func TestFoundationsAnalyticsBridgeNumericValidation(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), -1} {
		if validateMetric(AnalyticsMetric{Availability: "available", Value: &v}) == nil {
			t.Errorf("accepted numeric evidence %v", v)
		}
	}
	zero := 0.0
	if err := validateMetric(AnalyticsMetric{Availability: "available", Value: &zero}); err != nil {
		t.Fatal("observed zero rejected")
	}
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	q := analyticsBrowserQuery{From: now.Add(-time.Hour), To: now}
	one := 1.0
	empty := AnalyticsMetric{Availability: "unknown"}
	s := AnalyticsSummary{Surface: "studio", From: q.From, To: q.To, Now: now, Users: empty, Sessions: empty, SessionsPerUser: empty, AverageEngagedSeconds: empty, ActiveNow: empty, Active30m: empty, DAU: empty, WAU: empty, MAU: empty, TopRoutes: AnalyticsRanking{Availability: "unknown"}, TopFeatures: AnalyticsRanking{Availability: "unknown"}}
	cohort, returning := uint64(1), uint64(2)
	s.RetentionD7 = AnalyticsRetention{Availability: "available", CohortUsers: &cohort, ReturningUsers: &returning, Rate: &one}
	if validateSummary(s, "studio", q.From, q.To) == nil {
		t.Fatal("invalid retention denominator crossed internal boundary")
	}
	s.RetentionD7 = AnalyticsRetention{Availability: "unknown", CohortUsers: &cohort, Rate: &one}
	if validateSummary(s, "studio", q.From, q.To) == nil {
		t.Fatal("unavailable retention retained numeric evidence")
	}
}

func TestFoundationsQualitySourceEvidenceAndCatalogOrder(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	from := now.Add(-7 * 24 * time.Hour)
	at := now.Add(-time.Minute)
	zero, coverage := 0.0, 75.0
	qualitySurface := func(name string) AnalyticsQualitySurface {
		unknown := AnalyticsMetric{Availability: "unknown", Reason: "not_measured"}
		return AnalyticsQualitySurface{Surface: name, From: from, To: now, CoverageScope: "observed_events", LatestIngested: AnalyticsTimestamp{Availability: "available", Value: &at}, LatestOccurred: AnalyticsTimestamp{Availability: "unknown"}, Freshness: AnalyticsMetric{Availability: "available", Value: &zero}, IngestionLag: unknown, GeoCoverage: AnalyticsMetric{Availability: "available", Value: &coverage}, HeartbeatProducer: unknown, ConsentedCoverage: unknown, DuplicateEvents: unknown, RejectedEvents: unknown}
	}
	quality := AnalyticsDataQualityReport{Website: qualitySurface("website"), Studio: qualitySurface("studio")}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != analyticsInternalPrefix+"/data-quality" || r.Header.Get(analyticsSecretHeader) == "" {
			t.Error("unexpected internal read")
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(analyticsEnvelope[AnalyticsDataQualityReport]{Success: true, Data: quality}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	reader, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(testConfig(), &stubRepository{}, func() time.Time { return now }, withAnalytics(reader))
	w := request(h, http.MethodGet, adminPrefix+"data-quality", adminToken(t, testConfig()))
	if w.Code != 200 || calls != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response=%d calls=%d headers=%v", w.Code, calls, w.Header())
	}
	var out foundationQualityReport
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for i, m := range out.MetricCatalog {
		if m.ID != foundationSpecs[i].id || !strings.HasPrefix(m.SourceRoute, adminPrefix) || m.Source == "" || m.CoverageScope == "" || m.Reason == nil || *m.Reason == "" {
			t.Fatalf("unstable/incomplete entry: %+v", m)
		}
	}
	geo := foundationByID(t, out, "website_geo_coverage")
	if geo.Value == nil || *geo.Value != 75 || len(geo.BlockedCards) != 0 || geo.ProducerGap != "" {
		t.Fatalf("supported geography unavailable: %+v", geo)
	}
	freshness := foundationByID(t, out, "website_source_freshness")
	if freshness.Value == nil || *freshness.Value != 0 {
		t.Fatal("observed source zero became missing")
	}
	users := foundationByID(t, out, "website_users")
	if users.Value != nil || users.Availability != "unknown" || users.LatestSourceEventAt.Value == nil || !users.LatestSourceEventAt.Value.Equal(at) || users.SourceFreshness.Value == nil {
		t.Fatalf("freshness replaced history coverage: %+v", users)
	}
	for _, id := range []string{"successful_sessions_count", "comment_answer_correctness_rate", "provider_cost_per_live_minute", "llm_error_rate"} {
		m := foundationByID(t, out, id)
		if m.Value != nil || m.Availability != "unsupported" || m.SourceFreshness.Value != nil {
			t.Fatalf("unrelated event freshness established missing producer: %+v", m)
		}
	}
	// Malformed internal numeric evidence degrades the whole quality source and
	// leaves the actionable catalog available without leaking upstream details.
	quality.Website.GeoCoverage.Value = func() *float64 { v := 101.0; return &v }()
	w = request(h, http.MethodGet, adminPrefix+"data-quality", adminToken(t, testConfig()))
	if w.Code != 200 || calls != 2 {
		t.Fatalf("degraded response=%d calls=%d", w.Code, calls)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Reason != "analytics_unavailable_catalog_preserved" || out.Website.GeoCoverage.Value != nil {
		t.Fatalf("invalid evidence exposed: %+v", out)
	}
}

func TestFoundationsQualityPrivacyAndReadBudget(t *testing.T) {
	c := testConfig()
	a := &analyticsStub{err: errors.New("private provider token raw IP approve and rerun")}
	repo := &stubRepository{}
	h := newHandler(c, repo, time.Now, withAnalytics(a))
	if w := request(h, http.MethodGet, adminPrefix+"data-quality", merchantToken(t, c, "owner")); w.Code != 403 || len(a.calls) != 0 {
		t.Fatal("merchant read analytics")
	}
	w := request(h, http.MethodGet, adminPrefix+"data-quality", adminToken(t, c))
	if w.Code != 200 || len(a.calls) != 1 || strings.Contains(w.Body.String(), "private provider") || strings.Contains(w.Body.String(), "approve and rerun") {
		t.Fatalf("degraded quality=%d %s calls=%v", w.Code, w.Body.String(), a.calls)
	}
	h = newHandler(c, &stubRepository{auditErr: errors.New("audit down")}, time.Now, withAnalytics(a))
	before := len(a.calls)
	if w := request(h, http.MethodGet, adminPrefix+"data-quality", adminToken(t, c)); w.Code != 503 || len(a.calls) != before {
		t.Fatal("read before durable audit")
	}
}
