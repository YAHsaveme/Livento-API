package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
)

// Review F1: the Platform Admin analytics client calls
// GET /internal/v1/platform-admin/analytics/web with the shared internal secret.
// These regressions drive the real analytics-service router (buildRouter) with
// the existing WebTrafficService, and decode the response with the exact wire
// shape the Platform Admin client accepts (strict, unknown fields rejected).
const (
	m3ReviewWebPath      = "/internal/v1/platform-admin/analytics/web"
	m3ReviewSecretHeader = "X-Livento-Platform-Admin-Secret"
	m3ReviewSecretEnv    = "LIVENTO_PLATFORM_ADMIN_ANALYTICS_INTERNAL_SECRET"
	m3ReviewTenant       = "tenant-web"
	m3ReviewSite         = "livento-web"
)

// Mirror of platform-admin-service analytics_types.go. Parity is enforced by
// TestMVPM3ReviewPlatformAdminWireMirrorMatchesClientTypes.
type m3wMetric struct {
	ConsentCoverage        *domain.ProductConsentCoverage `json:"consent_coverage,omitempty"`
	Availability           string                         `json:"availability"`
	Value                  *float64                       `json:"value"`
	Reason                 string                         `json:"reason,omitempty"`
	Source                 string                         `json:"source,omitempty"`
	Population             string                         `json:"population,omitempty"`
	WindowSeconds          *int64                         `json:"window_seconds,omitempty"`
	SourceFreshnessSeconds *int64                         `json:"source_freshness_seconds,omitempty"`
	CoveredSessions        *uint64                        `json:"covered_sessions,omitempty"`
	TotalSessions          *uint64                        `json:"total_sessions,omitempty"`
	IntervalCapSeconds     *int64                         `json:"interval_cap_seconds,omitempty"`
}

type m3wBreakdown struct {
	Key    string `json:"key"`
	Events uint64 `json:"events"`
}

type m3wRanking struct {
	ConsentCoverage *domain.ProductConsentCoverage `json:"consent_coverage,omitempty"`
	Availability    string                         `json:"availability"`
	Items           []m3wBreakdown                 `json:"items"`
	Reason          string                         `json:"reason,omitempty"`
}

type m3wRetention struct {
	Availability   string   `json:"availability"`
	CohortUsers    *uint64  `json:"cohort_users"`
	ReturningUsers *uint64  `json:"returning_users"`
	Rate           *float64 `json:"rate"`
	Reason         string   `json:"reason,omitempty"`
}

type m3wSummary struct {
	ActiveWorkspaces      *m3wMetric                     `json:"active_workspaces,omitempty"`
	Funnel                *domain.AnalyticsProductFunnel `json:"funnel,omitempty"`
	Surface               string                         `json:"surface"`
	Population            string                         `json:"population"`
	From                  time.Time                      `json:"from"`
	To                    time.Time                      `json:"to"`
	Now                   time.Time                      `json:"now"`
	Users                 m3wMetric                      `json:"users"`
	Sessions              m3wMetric                      `json:"sessions"`
	SessionsPerUser       m3wMetric                      `json:"sessions_per_user"`
	AverageEngagedSeconds m3wMetric                      `json:"average_engaged_seconds"`
	ActiveNow             m3wMetric                      `json:"active_now"`
	Active30m             m3wMetric                      `json:"active_30m"`
	DAU                   m3wMetric                      `json:"dau"`
	WAU                   m3wMetric                      `json:"wau"`
	MAU                   m3wMetric                      `json:"mau"`
	TopRoutes             m3wRanking                     `json:"top_routes"`
	TopFeatures           m3wRanking                     `json:"top_features"`
	RetentionD7           m3wRetention                   `json:"retention_d7"`
}

type m3wPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Users     uint64    `json:"users"`
	Sessions  uint64    `json:"sessions"`
	Events    uint64    `json:"events"`
}

type m3wSeries struct {
	Availability string     `json:"availability"`
	Bucket       string     `json:"bucket"`
	Points       []m3wPoint `json:"points"`
	Reason       string     `json:"reason,omitempty"`
}

type m3wSurfaceReport struct {
	TimeZone string     `json:"time_zone"`
	Bucket   string     `json:"bucket"`
	Summary  m3wSummary `json:"summary"`
	Series   m3wSeries  `json:"series"`
}

type m3wEnvelope struct {
	Success bool             `json:"success"`
	Data    m3wSurfaceReport `json:"data"`
}

type m3ReviewReportCall struct {
	tenantID, siteID string
	period           domain.TimeRange
}

type m3ReviewWebRepository struct {
	quality      domain.WebTrafficQuality
	qualityCalls []m3ReviewReportCall
	report       domain.WebTrafficReport
	calls        []m3ReviewReportCall
}

func (r *m3ReviewWebRepository) WriteWebTrafficEvents(context.Context, []domain.WebTrafficEvent) error {
	return nil
}

func (r *m3ReviewWebRepository) WebTrafficReport(_ context.Context, tenantID, siteID string, period domain.TimeRange) (domain.WebTrafficReport, error) {
	r.calls = append(r.calls, m3ReviewReportCall{tenantID, siteID, period})
	return r.report, nil
}

func (r *m3ReviewWebRepository) WebTrafficQuality(_ context.Context, tenantID, siteID string, period domain.TimeRange) (domain.WebTrafficQuality, error) {
	r.qualityCalls = append(r.qualityCalls, m3ReviewReportCall{tenantID, siteID, period})
	return r.quality, nil
}

func m3ReviewSecret() string { return strings.Repeat("P", 48) }

// HCM day window [2026-10-16 00:00 +07, 2026-10-18 00:00 +07).
func m3ReviewWindow() (time.Time, time.Time) {
	return time.Date(2026, 10, 15, 17, 0, 0, 0, time.UTC), time.Date(2026, 10, 17, 17, 0, 0, 0, time.UTC)
}

// Built from the store's JSON tags so the review fix may change the ratio's Go
// type (e.g. nullable) without this fixture prescribing it.
func m3ReviewSummary(t *testing.T, raw string) domain.WebTrafficSummary {
	t.Helper()
	var summary domain.WebTrafficSummary
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		var counts map[string]any
		if json.Unmarshal([]byte(raw), &counts) != nil {
			t.Fatal(err)
		}
		delete(counts, "average_sessions_per_visitor")
		stripped, _ := json.Marshal(counts)
		summary = domain.WebTrafficSummary{}
		if err := json.Unmarshal(stripped, &summary); err != nil {
			t.Fatal(err)
		}
	}
	return summary
}

func m3ReviewPopulatedReport(t *testing.T) domain.WebTrafficReport {
	from, _ := m3ReviewWindow()
	return domain.WebTrafficReport{
		Summary: m3ReviewSummary(t, `{"page_views":5,"sessions":3,"unique_visitors":2,"clicks":1,"engaged_sessions":1,"average_sessions_per_visitor":1.5}`),
		Points: []domain.WebTrafficPoint{
			{Timestamp: from, PageViews: 3, Sessions: 2, UniqueVisitors: 2, Clicks: 1},
			{Timestamp: from.Add(24 * time.Hour), PageViews: 2, Sessions: 1, UniqueVisitors: 1},
		},
	}
}

func m3ReviewRouter(t *testing.T, secret string, repo *m3ReviewWebRepository) http.Handler {
	t.Helper()
	t.Setenv(m3ReviewSecretEnv, secret)
	t.Setenv("JWT_SECRET", strings.Repeat("j", 48)) // workspace JWT route stays mounted and enforcing
	service := usecase.NewWebTrafficService(repo, m3ReviewTenant, m3ReviewSite, strings.Repeat("v", 32), time.Second, nil)
	handler := analyticshttp.NewHandler(nil, 366, analyticshttp.WithWebTrafficService(service))
	return buildRouter(analyticsconfig.Load(), fakePinger{}, handler, nil, nil)
}

func m3ReviewQuery(from, to time.Time, bucket string) string {
	values := url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}, "bucket": {bucket}}
	return values.Encode()
}

func m3ReviewGet(router http.Handler, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func m3ReviewDecode(t *testing.T, rec *httptest.ResponseRecorder) m3wSurfaceReport {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("Platform Admin website adapter status=%d body=%s; route must exist and serve the client contract", rec.Code, rec.Body.String())
	}
	if media := strings.Split(rec.Header().Get("Content-Type"), ";")[0]; media != "application/json" {
		t.Fatalf("content type %q is rejected by the Platform Admin client", media)
	}
	decoder := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	decoder.DisallowUnknownFields()
	var envelope m3wEnvelope
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatalf("Platform Admin client strict decode failed: %v body=%s", err, rec.Body.String())
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("trailing payload is rejected by the Platform Admin client: %s", rec.Body.String())
	}
	if !envelope.Success {
		t.Fatalf("envelope success=false: %s", rec.Body.String())
	}
	return envelope.Data
}

func m3ReviewValidAvailability(value string) bool {
	switch value {
	case "available", "unknown", "unavailable", "unsupported":
		return true
	}
	return false
}

func m3ReviewCheckMetric(t *testing.T, name string, m m3wMetric) {
	t.Helper()
	if !m3ReviewValidAvailability(m.Availability) || (m.Availability == "available") != (m.Value != nil) {
		t.Errorf("%s availability/value mismatch: %+v", name, m)
	}
}

func TestMVPM3ReviewPlatformAdminWebRouteServesBoundedHCMWebsiteReport(t *testing.T) {
	repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	from, to := m3ReviewWindow()
	// A tenant hint from the caller must never retarget the platform website.
	rec := m3ReviewGet(router, m3ReviewWebPath+"?"+m3ReviewQuery(from, to, "day")+"&tenant_id=other-tenant&site_id=other-site", map[string]string{m3ReviewSecretHeader: m3ReviewSecret()})
	out := m3ReviewDecode(t, rec)
	if strings.Contains(rec.Body.String(), m3ReviewSecret()) {
		t.Fatal("internal secret echoed in response")
	}

	if len(repo.calls) != 1 {
		t.Fatalf("WebTrafficReport calls=%d, want exactly 1 bounded query", len(repo.calls))
	}
	call := repo.calls[0]
	if call.tenantID != m3ReviewTenant || call.siteID != m3ReviewSite {
		t.Errorf("query targeted tenant=%q site=%q; want configured website %q/%q", call.tenantID, call.siteID, m3ReviewTenant, m3ReviewSite)
	}
	if !call.period.From.Equal(from) || !call.period.To.Equal(to) || call.period.Bucket != "day" {
		t.Errorf("bounded query not passed through: %+v", call.period)
	}

	if out.TimeZone != "Asia/Ho_Chi_Minh" || out.Bucket != "day" || out.Series.Bucket != "day" {
		t.Errorf("HCM bucket semantics lost: tz=%q bucket=%q series=%q", out.TimeZone, out.Bucket, out.Series.Bucket)
	}
	s := out.Summary
	if s.Surface != "website" || s.Population != "consented_visitor_ids" {
		t.Errorf("website population relabeled: surface=%q population=%q", s.Surface, s.Population)
	}
	if !s.From.Equal(from) || !s.To.Equal(to) || s.Now.IsZero() {
		t.Errorf("summary window/clock wrong: from=%s to=%s now=%s", s.From, s.To, s.Now)
	}
	for name, m := range map[string]m3wMetric{
		"users": s.Users, "sessions": s.Sessions, "sessions_per_user": s.SessionsPerUser,
		"average_engaged_seconds": s.AverageEngagedSeconds, "active_now": s.ActiveNow, "active_30m": s.Active30m,
		"dau": s.DAU, "wau": s.WAU, "mau": s.MAU,
	} {
		m3ReviewCheckMetric(t, name, m)
	}
	if s.Users.Value == nil || *s.Users.Value != 2 {
		t.Errorf("users must be consented unique visitors (2): %+v", s.Users)
	}
	if s.Sessions.Value == nil || *s.Sessions.Value != 3 {
		t.Errorf("sessions must be website sessions (3): %+v", s.Sessions)
	}
	if s.SessionsPerUser.Value == nil || *s.SessionsPerUser.Value != 1.5 {
		t.Errorf("sessions_per_user must be sessions/visitors (1.5): %+v", s.SessionsPerUser)
	}
	// No heartbeat engine exists: duration and active counts must not be numeric.
	for name, m := range map[string]m3wMetric{"average_engaged_seconds": s.AverageEngagedSeconds, "active_now": s.ActiveNow, "active_30m": s.Active30m} {
		if m.Value != nil || m.Availability == "available" {
			t.Errorf("%s fabricated without a heartbeat producer: %+v", name, m)
		}
	}
	for _, ranking := range []m3wRanking{s.TopRoutes, s.TopFeatures} {
		if !m3ReviewValidAvailability(ranking.Availability) || (ranking.Availability != "available" && len(ranking.Items) > 0) || len(ranking.Items) > 8 {
			t.Errorf("ranking violates client contract: %+v", ranking)
		}
	}
	if !m3ReviewValidAvailability(s.RetentionD7.Availability) {
		t.Errorf("retention availability invalid: %+v", s.RetentionD7)
	}

	if !m3ReviewValidAvailability(out.Series.Availability) || (out.Series.Availability != "available" && len(out.Series.Points) != 0) {
		t.Fatalf("series availability invalid: %+v", out.Series)
	}
	if out.Series.Availability == "available" {
		want := m3ReviewPopulatedReport(t).Points
		if len(out.Series.Points) != len(want) {
			t.Fatalf("series points=%d want %d", len(out.Series.Points), len(want))
		}
		for i, point := range out.Series.Points {
			if !point.Timestamp.Equal(want[i].Timestamp) || point.Users != want[i].UniqueVisitors || point.Sessions != want[i].Sessions {
				t.Errorf("point %d lost HCM label or population: got %+v want %+v", i, point, want[i])
			}
		}
	}
}

func TestMVPM3ReviewPlatformAdminWebEmptyWindowHasNoFakeSessionFrequency(t *testing.T) {
	repo := &m3ReviewWebRepository{report: domain.WebTrafficReport{}}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	from, to := m3ReviewWindow()
	out := m3ReviewDecode(t, m3ReviewGet(router, m3ReviewWebPath+"?"+m3ReviewQuery(from, to, "day"), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()}))
	m3ReviewCheckMetric(t, "sessions_per_user", out.Summary.SessionsPerUser)
	if out.Summary.SessionsPerUser.Value != nil || out.Summary.SessionsPerUser.Availability == "available" {
		t.Fatalf("zero visitors produced a measured sessions_per_user: %+v", out.Summary.SessionsPerUser)
	}
	for name, metric := range map[string]m3wMetric{"users": out.Summary.Users, "sessions": out.Summary.Sessions} {
		if metric.Availability != "available" || metric.Value == nil || *metric.Value != 0 {
			t.Errorf("%s lost its measured zero: %+v", name, metric)
		}
	}
}

func TestMVPM3ReviewPlatformAdminWebRouteRequiresInternalSecret(t *testing.T) {
	from, to := m3ReviewWindow()
	target := m3ReviewWebPath + "?" + m3ReviewQuery(from, to, "day")
	for name, headers := range map[string]map[string]string{
		"missing":          {},
		"wrong":            {m3ReviewSecretHeader: strings.Repeat("Q", 48)},
		"prefix":           {m3ReviewSecretHeader: m3ReviewSecret()[:32]},
		"generic_internal": {"X-Livento-Internal-Secret": m3ReviewSecret()},
		"bearer_only":      {"Authorization": "Bearer " + m3ReviewSecret()},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
			rec := m3ReviewGet(m3ReviewRouter(t, m3ReviewSecret(), repo), target, headers)
			if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
				t.Errorf("status=%d, want 401/403 for unauthenticated internal call", rec.Code)
			}
			if len(repo.calls) != 0 || strings.Contains(rec.Body.String(), "page_views") {
				t.Errorf("unauthenticated request reached WebTrafficReport (%d calls)", len(repo.calls))
			}
		})
	}
	t.Run("unconfigured_secret_fails_closed", func(t *testing.T) {
		for _, provided := range []string{"", m3ReviewSecret()} {
			repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
			rec := m3ReviewGet(m3ReviewRouter(t, "", repo), target, map[string]string{m3ReviewSecretHeader: provided})
			if rec.Code == http.StatusOK || len(repo.calls) != 0 {
				t.Errorf("unconfigured secret served report (status=%d calls=%d)", rec.Code, len(repo.calls))
			}
		}
	})
}

func TestMVPM3ReviewPlatformAdminWebRouteRejectsUnboundedQuery(t *testing.T) {
	from, to := m3ReviewWindow()
	for name, query := range map[string]string{
		"missing_all_bounds": "",
		"missing_from":       "to=" + url.QueryEscape(to.Format(time.RFC3339)) + "&bucket=day",
		"missing_to":         "from=" + url.QueryEscape(from.Format(time.RFC3339)) + "&bucket=day",
		"duplicate_from":     m3ReviewQuery(from, to, "day") + "&from=" + url.QueryEscape(from.Format(time.RFC3339)),
		"duplicate_to":       m3ReviewQuery(from, to, "day") + "&to=" + url.QueryEscape(to.Format(time.RFC3339)),
		"over_366_days":      m3ReviewQuery(to.Add(-367*24*time.Hour), to, "day"),
		"inverted":           m3ReviewQuery(to, from, "day"),
		"hour_bucket":        m3ReviewQuery(from, to, "hour"),
		"bad_from":           "from=yesterday&to=" + url.QueryEscape(to.Format(time.RFC3339)) + "&bucket=day",
		"empty_bucket":       m3ReviewQuery(from, to, ""),
		"duplicate_bucket":   m3ReviewQuery(from, to, "day") + "&bucket=week",
	} {
		t.Run(name, func(t *testing.T) {
			repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
			rec := m3ReviewGet(m3ReviewRouter(t, m3ReviewSecret(), repo), m3ReviewWebPath+"?"+query, map[string]string{m3ReviewSecretHeader: m3ReviewSecret()})
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status=%d, want 400 for unbounded/invalid query", rec.Code)
			}
			if len(repo.calls) != 0 {
				t.Errorf("invalid query reached WebTrafficReport: %+v", repo.calls)
			}
		})
	}
}

func TestMVPM3ReviewPlatformAdminAdapterAddsNoFakeProducers(t *testing.T) {
	// This fixture contains no Studio, realtime, or geography evidence.
	// If such a route answers at all, it must not publish an available measurement.
	from, to := m3ReviewWindow()
	repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	for _, path := range []string{"/studio", "/realtime", "/geography"} {
		rec := m3ReviewGet(router, "/internal/v1/platform-admin/analytics"+path+"?"+m3ReviewQuery(from, to, "day"), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()})
		if rec.Code == http.StatusOK && strings.Contains(strings.ReplaceAll(rec.Body.String(), " ", ""), `"availability":"available"`) {
			t.Errorf("%s fabricated a producer: %s", path, rec.Body.String())
		}
	}
	// The internal secret must not unlock workspace JWT analytics.
	rec := m3ReviewGet(router, "/api/v1/workspaces/"+m3ReviewTenant+"/analytics/web-traffic?"+m3ReviewQuery(from, to, "day"), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("platform admin secret reached workspace analytics: status=%d", rec.Code)
	}
}

// Source-level parity: the analytics-service route/header and the mirror wire
// shape must match what the Platform Admin client actually sends and decodes.
func m3ReviewParse(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return file
}

func TestMVPM3ReviewPlatformAdminClientTargetsThisRoute(t *testing.T) {
	file := m3ReviewParse(t, "../platform-admin-service/analytics_client.go")
	consts := map[string]string{}
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if i < len(spec.Values) {
				if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					consts[name.Name], _ = strconv.Unquote(lit.Value)
				}
			}
		}
		return true
	})
	if consts["analyticsInternalPrefix"]+"/web" != m3ReviewWebPath {
		t.Errorf("client prefix %q does not reach %s", consts["analyticsInternalPrefix"], m3ReviewWebPath)
	}
	if consts["analyticsSecretHeader"] != m3ReviewSecretHeader {
		t.Errorf("client header %q != %q", consts["analyticsSecretHeader"], m3ReviewSecretHeader)
	}
	adminMain := m3ReviewParse(t, "../platform-admin-service/main.go")
	found := false
	ast.Inspect(adminMain, func(node ast.Node) bool {
		if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && lit.Value == strconv.Quote(m3ReviewSecretEnv) {
			found = true
		}
		return !found
	})
	if !found {
		t.Errorf("platform-admin no longer reads %s; shared secret contract drifted", m3ReviewSecretEnv)
	}
}

func TestMVPM3ReviewPlatformAdminWireMirrorMatchesClientTypes(t *testing.T) {
	file := m3ReviewParse(t, "../platform-admin-service/analytics_types.go")
	clientTags := map[string][]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typeSpec := spec.(*ast.TypeSpec)
			structType, ok := typeSpec.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, field := range structType.Fields.List {
				if field.Tag == nil {
					continue
				}
				raw, _ := strconv.Unquote(field.Tag.Value)
				clientTags[typeSpec.Name.Name] = append(clientTags[typeSpec.Name.Name], reflect.StructTag(raw).Get("json"))
			}
		}
	}
	for clientType, mirror := range map[string]any{
		"AnalyticsMetric": m3wMetric{}, "AnalyticsBreakdown": m3wBreakdown{}, "AnalyticsRanking": m3wRanking{},
		"AnalyticsRetention": m3wRetention{}, "AnalyticsSummary": m3wSummary{}, "AnalyticsPoint": m3wPoint{},
		"AnalyticsSeries": m3wSeries{}, "AnalyticsSurfaceReport": m3wSurfaceReport{},
	} {
		typ := reflect.TypeOf(mirror)
		var got []string
		for i := 0; i < typ.NumField(); i++ {
			got = append(got, typ.Field(i).Tag.Get("json"))
		}
		if !reflect.DeepEqual(got, clientTags[clientType]) {
			t.Errorf("%s wire tags drifted: mirror=%v client=%v", clientType, got, clientTags[clientType])
		}
	}
}
