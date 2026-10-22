package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type analyticsStub struct {
	calls    []string
	err      error
	activity AnalyticsUserActivityReport
}

func (a *analyticsStub) Surface(_ context.Context, surface string, _, _ time.Time, bucket string) (AnalyticsSurfaceReport, error) {
	a.calls = append(a.calls, "surface:"+surface+":"+bucket)
	if surface == "web" {
		surface = "website"
	}
	return AnalyticsSurfaceReport{Bucket: bucket, TimeZone: businessTimeZone, Summary: AnalyticsSummary{Population: analyticsPopulation(surface)}}, a.err
}
func (a *analyticsStub) Realtime(context.Context) (AnalyticsRealtimeReport, error) {
	a.calls = append(a.calls, "realtime")
	return AnalyticsRealtimeReport{StudioPopulation: analyticsPopulation("studio")}, a.err
}
func (a *analyticsStub) Geography(_ context.Context, _, _ time.Time, _ string) (AnalyticsGeographyReport, error) {
	a.calls = append(a.calls, "geography")
	return AnalyticsGeographyReport{}, a.err
}
func (a *analyticsStub) DataQuality(_ context.Context, _, _ time.Time, _ string) (AnalyticsDataQualityReport, error) {
	a.calls = append(a.calls, "data-quality")
	return AnalyticsDataQualityReport{}, a.err
}
func (a *analyticsStub) UserActivity(_ context.Context, ids []string, _, _ time.Time) (AnalyticsUserActivityReport, error) {
	a.calls = append(a.calls, "user-activity")
	return a.activity, a.err
}

func TestB6AnalyticsRoutesReuseAdminAuthRateAndAuditFlow(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	repo := &stubRepository{}
	analytics := &analyticsStub{}
	h := newHandler(c, repo, func() time.Time { return now }, withAnalytics(analytics))
	admin := adminToken(t, c)
	merchant := merchantToken(t, c, "owner")
	cases := []struct{ path, route, call string }{
		{adminPrefix + "analytics/web?bucket=day", "analytics-web", "surface:web:day"},
		{adminPrefix + "analytics/studio?bucket=week", "analytics-studio", "surface:studio:week"},
		{adminPrefix + "analytics/realtime", "analytics-realtime", "realtime"},
		{adminPrefix + "analytics/geography?bucket=month", "analytics-geography", "geography"},
		{adminPrefix + "data-quality?bucket=day", "data-quality", "data-quality"},
	}
	for _, tc := range cases {
		t.Run(tc.route, func(t *testing.T) {
			beforeCalls := len(analytics.calls)
			beforeAudits := len(repo.audits)
			w := request(h, http.MethodGet, tc.path, merchant)
			if w.Code != http.StatusForbidden || len(analytics.calls) != beforeCalls {
				t.Fatalf("merchant status=%d calls=%v", w.Code, analytics.calls)
			}
			if len(repo.audits) != beforeAudits+1 || repo.audits[len(repo.audits)-1].Route != tc.route || repo.audits[len(repo.audits)-1].Outcome != "denied" {
				t.Fatalf("merchant audit=%+v", repo.audits)
			}
			w = request(h, http.MethodGet, tc.path, admin)
			if w.Code != http.StatusOK || len(analytics.calls) != beforeCalls+1 || analytics.calls[len(analytics.calls)-1] != tc.call {
				t.Fatalf("admin status=%d body=%s calls=%v", w.Code, w.Body.String(), analytics.calls)
			}
			if repo.audits[len(repo.audits)-1].Route != tc.route || repo.audits[len(repo.audits)-1].Outcome != "allowed" {
				t.Fatalf("admin audit=%+v", repo.audits[len(repo.audits)-1])
			}
		})
	}
}

func TestB6AnalyticsRouteFailureIsGenericAndNoSecretLeaks(t *testing.T) {
	c := testConfig()
	c.AnalyticsInternalSecret = strings.Repeat("x", 32)
	repo := &stubRepository{}
	analytics := &analyticsStub{err: errors.New("private upstream " + c.AnalyticsInternalSecret)}
	h := newHandler(c, repo, time.Now, withAnalytics(analytics))
	w := request(h, http.MethodGet, adminPrefix+"analytics/web", adminToken(t, c))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_ANALYTICS_UNAVAILABLE") || strings.Contains(w.Body.String(), c.AnalyticsInternalSecret) || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("response=%d %s", w.Code, w.Body.String())
	}
	if len(repo.audits) != 2 || repo.audits[0].Outcome != "allowed" || repo.audits[1].Outcome != "unavailable" {
		t.Fatalf("audits=%+v", repo.audits)
	}
}

func TestB6UsersAnalyticsEnrichmentAndUnavailableFallback(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	analytics := &analyticsStub{activity: AnalyticsUserActivityReport{Availability: "available", Items: []AnalyticsUserActivity{{UserID: operatorSubject, LastActivityAt: &at, ActiveInWindow: boolPtr(true)}}}}
	repo := &stubRepository{}
	h := newHandler(c, repo, func() time.Time { return now }, withAnalytics(analytics))
	w := request(h, http.MethodGet, adminPrefix+"users", adminToken(t, c))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out AdminUsersResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].LastActivity.Availability != "available" || out.Items[0].LastActivity.Value == nil || !out.Items[0].LastActivity.Value.Equal(at) {
		t.Fatalf("enriched=%+v", out.Items)
	}

	analytics.err = errors.New("analytics down")
	analytics.activity = AnalyticsUserActivityReport{}
	repo2 := &stubRepository{}
	h = newHandler(c, repo2, func() time.Time { return now }, withAnalytics(analytics))
	w = request(h, http.MethodGet, adminPrefix+"users", adminToken(t, c))
	if w.Code != http.StatusOK {
		t.Fatalf("degraded status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Items[0].LastActivity.Availability != "unknown" || out.Items[0].LastActivity.Value != nil {
		t.Fatalf("analytics failure fabricated last activity: %+v", out.Items[0].LastActivity)
	}
	if out.Items[0].LastActivity.Reason == "" {
		t.Fatal("missing unavailable reason")
	}
}

func boolPtr(v bool) *bool { return &v }

func TestB6AnalyticsQueryIsValidatedBeforeUnavailableClient(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	repo := &stubRepository{}
	h := newHandler(c, repo, func() time.Time { return now })
	admin := adminToken(t, c)
	w := request(h, http.MethodGet, adminPrefix+"analytics/web?bucket=hour", admin)
	if w.Code != http.StatusBadRequest || len(repo.audits) != 1 || repo.audits[0].Outcome != "invalid_request" {
		t.Fatalf("invalid request status=%d audits=%+v", w.Code, repo.audits)
	}
	repo.audits = nil
	w = request(h, http.MethodGet, adminPrefix+"analytics/web?bucket=day", admin)
	if w.Code != http.StatusServiceUnavailable || len(repo.audits) != 2 || repo.audits[0].Outcome != "allowed" || repo.audits[0].Query == nil || repo.audits[1].Outcome != "unavailable" {
		t.Fatalf("valid unavailable status=%d audits=%+v", w.Code, repo.audits)
	}
}

func TestB6AnalyticsNeverReadsBeforeDurableAllowedAudit(t *testing.T) {
	c := testConfig()
	repo := &stubRepository{auditErr: errors.New("audit unavailable")}
	analytics := &analyticsStub{}
	h := newHandler(c, repo, time.Now, withAnalytics(analytics))
	w := request(h, http.MethodGet, adminPrefix+"analytics/web?bucket=day", adminToken(t, c))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_AUDIT_UNAVAILABLE") || len(analytics.calls) != 0 {
		t.Fatalf("status=%d body=%s analytics=%v", w.Code, w.Body.String(), analytics.calls)
	}
}
