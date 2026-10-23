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
	code := http.StatusNotFound
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err = client.Surface(context.Background(), "studio", now.Add(-time.Hour), now, "day"); err != errAnalyticsNotEnabled {
		t.Fatalf("404 must read as not enabled, got %v", err)
	}
	code = http.StatusServiceUnavailable
	if _, err = client.Surface(context.Background(), "studio", now.Add(-time.Hour), now, "day"); err != errAnalyticsUnavailable {
		t.Fatalf("503 must stay an outage, got %v", err)
	}
}
