package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProductUsageStudioClientCoverageAndFunnelContract(t *testing.T) {
	now := time.Now().UTC()
	from, to := now.Add(-time.Hour), now
	one, total := uint64(1), uint64(10)
	value := float64(1)
	fresh := int64(0)
	window, cap := int64(3600), int64(45)
	coverage := &AnalyticsConsentCoverage{Availability: "available", GrantedUsers: &one, TotalUsers: &total, Scope: "current_active_accounts", AsOf: now}
	count := AnalyticsMetric{Availability: "available", Value: &value, ConsentCoverage: coverage}
	missing := AnalyticsMetric{Availability: "unknown", Reason: "business_stream_source_not_joined", ConsentCoverage: coverage}
	active := count
	active.Source = "consented_studio_heartbeat"
	active.Population = analyticsPopulation("studio")
	ttl := int64(120)
	active.WindowSeconds = &ttl
	active.SourceFreshnessSeconds = &fresh
	active.CoveredSessions = &one
	active.TotalSessions = &one
	active30 := active
	ttl30 := int64(1800)
	active30.WindowSeconds = &ttl30
	engagement := count
	engagement.Source = "consented_studio_visible_heartbeats"
	engagement.Population = "seconds/covered_studio_session"
	engagement.WindowSeconds = &window
	engagement.IntervalCapSeconds = &cap
	engagement.SourceFreshnessSeconds = &fresh
	engagement.CoveredSessions = &one
	engagement.TotalSessions = &one
	report := AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: "day", Summary: AnalyticsSummary{Surface: "studio", Population: analyticsPopulation("studio"), From: from, To: to, Now: now, Users: count, Sessions: count, SessionsPerUser: count, AverageEngagedSeconds: engagement, ActiveNow: active, Active30m: active30, DAU: count, WAU: count, MAU: count, TopRoutes: AnalyticsRanking{Availability: "available", Items: []AnalyticsBreakdown{{Key: "live-studio", Events: 3}}, ConsentCoverage: coverage}, TopFeatures: AnalyticsRanking{Availability: "unknown", Reason: "no_data", ConsentCoverage: coverage}, RetentionD7: AnalyticsRetention{Availability: "unavailable", Reason: "retention_cohort_source_missing"}, ActiveWorkspaces: &count, Funnel: &AnalyticsProductFunnel{ProjectCreate: count, LivePrepare: count, LiveStarted: missing, LiveSucceeded: missing}}, Series: AnalyticsSeries{Availability: "available", Bucket: "day", Points: []AnalyticsPoint{}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": report})
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.Surface(context.Background(), "studio", from, to, "day")
	if err != nil {
		t.Fatal(err)
	}
	if *got.Summary.Users.ConsentCoverage.TotalUsers != 10 || got.Summary.Funnel.LiveSucceeded.Value != nil {
		t.Fatal("sample represented as population or fake live count")
	}
	bad := uint64(11)
	coverage.GrantedUsers = &bad
	if _, err = client.Surface(context.Background(), "studio", from, to, "day"); err == nil {
		t.Fatal("impossible coverage accepted")
	}
	coverage.GrantedUsers = &one
	report.Summary.Funnel.LiveSucceeded.Value = &value
	if _, err = client.Surface(context.Background(), "studio", from, to, "day"); err == nil {
		t.Fatal("unknown business metric carried a number")
	}
}

func TestAnalyticsProducerDisabledIsNotEnabledNotOutage(t *testing.T) {
	status, body := http.StatusNotFound, `{"success":false,"error":{"code":"PRODUCT_USAGE_DISABLED","message":"off"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	studio := func() error {
		_, e := client.Surface(context.Background(), "studio", now.Add(-time.Hour), now, "day")
		return e
	}
	realtime := func() error { _, e := client.Realtime(context.Background()); return e }
	for name, call := range map[string]func() error{"studio": studio, "realtime": realtime} {
		if err = call(); err != errAnalyticsNotEnabled {
			t.Fatalf("%s: explicit switch-off must read as not enabled, got %v", name, err)
		}
		for _, c := range []struct {
			status int
			body   string
		}{{404, ``}, {404, `<html>nope</html>`}, {404, `{"error":{"code":"OTHER"}}`}, {503, `{"error":{"code":"PRODUCT_USAGE_DISABLED"}}`}} {
			status, body = c.status, c.body
			if err = call(); err != errAnalyticsUnavailable {
				t.Fatalf("%s: %d %q must stay an outage, got %v", name, c.status, c.body, err)
			}
		}
		status, body = 404, `{"success":false,"error":{"code":"PRODUCT_USAGE_DISABLED"}}`
	}
}

func TestAnalyticsGeographyMissingProducerIsNotEnabledOthersStayOutage(t *testing.T) {
	// Producer without a geography route: bare 404 everywhere.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	from := now.Add(-time.Hour)
	if _, err = client.Geography(context.Background(), from, now, "day"); err != errAnalyticsNotEnabled {
		t.Fatalf("geography bare 404 must be not enabled, got %v", err)
	}
	for _, s := range []string{"web", "studio"} {
		if _, err = client.Surface(context.Background(), s, from, now, "day"); err != errAnalyticsUnavailable {
			t.Fatalf("%s bare 404 must stay outage, got %v", s, err)
		}
	}
	if _, err = client.Realtime(context.Background()); err != errAnalyticsUnavailable {
		t.Fatalf("realtime bare 404 must stay outage, got %v", err)
	}
	c := testConfig()
	h := newHandler(c, &stubRepository{}, func() time.Time { return now }, withAnalytics(client))
	for route, want := range map[string]int{"analytics/geography": 404, "analytics/web": 503, "analytics/studio": 503, "analytics/realtime": 503} {
		q := "?from=" + from.Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339)
		if route == "analytics/realtime" {
			q = ""
		}
		w := request(h, http.MethodGet, adminPrefix+route+q, adminToken(t, c))
		if w.Code != want {
			t.Fatalf("%s: status %d want %d body=%s", route, w.Code, want, w.Body.String())
		}
		if route == "analytics/geography" && !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_ANALYTICS_NOT_ENABLED") {
			t.Fatalf("geography body: %s", w.Body.String())
		}
	}
}
