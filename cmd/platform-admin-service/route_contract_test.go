package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

type phase2RouteRepository struct{ feedbackRouteRepo }

func (r *phase2RouteRepository) Dashboard(ctx context.Context, q query, scope string, now time.Time) (dashboard, error) {
	err := r.recordFeedbackRead(ctx, feedbackQuery{})
	return dashboard{Scope: scope, GeneratedAt: now, Window: window{q.From, q.To}}, err
}

func (r *phase2RouteRepository) AdminCommunications(ctx context.Context, q businessQuery) (AdminCommunicationsResult, error) {
	err := r.recordFeedbackRead(ctx, feedbackQuery{})
	return AdminCommunicationsResult{ContractVersion: "1.0", Window: window{q.From, q.To}, TimeZone: businessTimeZone}, err
}

type phase2AnalyticsReader struct {
	analyticsStub
	repo *phase2RouteRepository
}

func (a *phase2AnalyticsReader) beforeRead(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 5*time.Second || len(a.repo.audits) == 0 || a.repo.audits[len(a.repo.audits)-1].Outcome != "allowed" {
		return errors.New("missing bounded context or pre-read audit")
	}
	return nil
}

func (a *phase2AnalyticsReader) Surface(ctx context.Context, surface string, from, to time.Time, bucket string) (AnalyticsSurfaceReport, error) {
	a.err = a.beforeRead(ctx)
	return a.analyticsStub.Surface(ctx, surface, from, to, bucket)
}
func (a *phase2AnalyticsReader) Realtime(ctx context.Context) (AnalyticsRealtimeReport, error) {
	a.err = a.beforeRead(ctx)
	return a.analyticsStub.Realtime(ctx)
}
func (a *phase2AnalyticsReader) Geography(ctx context.Context, from, to time.Time, bucket string) (AnalyticsGeographyReport, error) {
	a.err = a.beforeRead(ctx)
	return a.analyticsStub.Geography(ctx, from, to, bucket)
}
func (a *phase2AnalyticsReader) DataQuality(ctx context.Context, from, to time.Time, bucket string) (AnalyticsDataQualityReport, error) {
	a.err = a.beforeRead(ctx)
	return a.analyticsStub.DataQuality(ctx, from, to, bucket)
}
func (a *phase2AnalyticsReader) UserActivity(ctx context.Context, ids []string, from, to time.Time) (AnalyticsUserActivityReport, error) {
	a.err = a.beforeRead(ctx)
	return a.analyticsStub.UserActivity(ctx, ids, from, to)
}

func (r *phase2RouteRepository) AdminSurveyCandidates(ctx context.Context, q surveyQuery) (SurveyContactPage, error) {
	err := r.recordFeedbackRead(ctx, feedbackQuery{})
	return SurveyContactPage{Availability: "available", Channel: q.Channel, Cohort: q.Cohort, Items: []SurveyContact{}, Limit: q.Limit}, err
}

// Existing family tests prove each typed response. This closes the missing
// all-route matrix for default-off, shared admission and audit-before-read.
func TestPhase2EveryAdminRouteGuardContract(t *testing.T) {
	paths := []struct{ path, route string }{
		{"dashboard", "dashboard"}, {"overview", "overview"}, {"users", "users"},
		{"revenue", "revenue"}, {"merchants", "merchants"}, {"audit-security", "audit-security"},
		{"analytics/web", "analytics-web"}, {"analytics/studio", "analytics-studio"},
		{"analytics/realtime", "analytics-realtime"}, {"analytics/geography", "analytics-geography"},
		{"data-quality", "data-quality"}, {"feedback/summary", "feedback-summary"},
		{"feedback", "feedback-list"}, {"survey-contacts?channel=email&cohort=new_customer", "survey-contacts"},
		{"operations/communications", "operations-communications"},
	}
	for _, tc := range paths {
		t.Run(tc.route, func(t *testing.T) {
			c := testConfig()
			token := adminToken(t, c)
			for _, guard := range []string{"success", "off", "anonymous", "merchant", "write", "put", "patch", "delete", "audit-failure", "rate"} {
				t.Run(guard, func(t *testing.T) {
					repo := &phase2RouteRepository{}
					analytics := &phase2AnalyticsReader{repo: repo}
					method, auth, want, outcome := http.MethodGet, token, http.StatusOK, "allowed"
					cfg := c
					switch guard {
					case "off":
						cfg.Enabled, want = false, http.StatusNotFound
					case "anonymous":
						auth, want, outcome = "", http.StatusUnauthorized, "denied"
					case "merchant":
						auth, want, outcome = merchantToken(t, c, "owner"), http.StatusForbidden, "denied"
					case "write":
						method, want, outcome = http.MethodPost, http.StatusNotFound, "invalid_request"
					case "put", "patch", "delete":
						method, want, outcome = map[string]string{"put": http.MethodPut, "patch": http.MethodPatch, "delete": http.MethodDelete}[guard], http.StatusNotFound, "invalid_request"
					case "audit-failure":
						repo.auditErr, want = errors.New("unavailable"), http.StatusServiceUnavailable
					case "rate":
						want, outcome = http.StatusTooManyRequests, "rate_limited"
					}
					now := time.Now().UTC()
					h := newHandler(cfg, repo, func() time.Time { return now }, withAnalytics(analytics))
					if guard == "rate" {
						for i := 0; i < adminRateLimitPerMinute; i++ {
							// Admission is shared per subject, across route families.
							if w := request(h, method, adminPrefix+"dashboard", auth); w.Code != http.StatusOK {
								t.Fatalf("route registration/admission %d: %d %s", i, w.Code, w.Body.String())
							}
						}
					}
					before := repo.reads + len(analytics.calls)
					w := request(h, method, adminPrefix+tc.path, auth)
					reads := repo.reads + len(analytics.calls) - before
					if w.Code != want || (guard == "success" && reads < 1) || (guard != "success" && reads != 0) {
						t.Fatalf("guard status=%d want=%d; protected read executed=%v", w.Code, want, repo.reads+len(analytics.calls) != before)
					}
					if guard == "off" {
						if len(repo.audits) != 0 {
							t.Fatal("disabled route touched audit dependency")
						}
					} else if len(repo.audits) == 0 || repo.audits[len(repo.audits)-1].Route != tc.route || repo.audits[len(repo.audits)-1].Outcome != outcome {
						t.Fatalf("missing normalized audit: %+v", repo.audits)
					}
				})
			}
		})
	}
}
