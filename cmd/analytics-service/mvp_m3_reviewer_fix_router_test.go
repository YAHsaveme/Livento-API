package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// F1: inspect the production router, then cross the real HTTP handler and
// WebTrafficService. Only persistence is replaced by the existing recording fake.
func TestMVPM3ReviewerFixInternalWebsiteRouterWiring(t *testing.T) {
	repo := &m3ReviewWebRepository{report: m3ReviewPopulatedReport(t)}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	routes, ok := router.(chi.Routes)
	if !ok {
		t.Fatal("production buildRouter must expose its route inventory")
	}
	found := false
	if err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet && route == m3ReviewWebPath {
			found = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Errorf("production analytics-service router has no GET %s", m3ReviewWebPath)
	}

	from, to := m3ReviewWindow()
	for _, bucket := range []string{"day", "week", "month", "year"} {
		t.Run(bucket, func(t *testing.T) {
			repo.calls = nil
			out := m3ReviewDecode(t, m3ReviewGet(router, m3ReviewWebPath+"?"+m3ReviewQuery(from, to, bucket), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()}))
			if len(repo.calls) != 1 {
				t.Fatalf("repository calls=%d, want one through WebTrafficService", len(repo.calls))
			}
			call := repo.calls[0]
			if call.tenantID != m3ReviewTenant || call.siteID != m3ReviewSite || !call.period.From.Equal(from) || !call.period.To.Equal(to) || call.period.Bucket != bucket {
				t.Fatalf("configured site and bounded query not forwarded: %+v", call)
			}
			if out.TimeZone != "Asia/Ho_Chi_Minh" || out.Bucket != bucket || out.Summary.Surface != "website" || out.Summary.Population != "consented_visitor_ids" {
				t.Errorf("website calendar/population contract lost: %+v", out)
			}
			for name, metric := range map[string]m3wMetric{
				"duration": out.Summary.AverageEngagedSeconds, "active_now": out.Summary.ActiveNow, "active_30m": out.Summary.Active30m,
			} {
				if metric.Value != nil || metric.Availability == "available" {
					t.Errorf("%s fabricated without a heartbeat producer: %+v", name, metric)
				}
			}
		})
	}
}

func TestMVPM3ReviewerFixInternalWebsiteAuthAndBounds(t *testing.T) {
	from, to := m3ReviewWindow()
	validQuery := m3ReviewQuery(from, to, "day")
	for _, tc := range []struct {
		name, secret, query string
		headers             map[string]string
		want                int
	}{
		{"missing_secret", m3ReviewSecret(), validQuery, nil, http.StatusUnauthorized},
		{"wrong_secret", m3ReviewSecret(), validQuery, map[string]string{m3ReviewSecretHeader: strings.Repeat("Q", 48)}, http.StatusUnauthorized},
		{"wrong_auth_convention", m3ReviewSecret(), validQuery, map[string]string{"Authorization": "Bearer " + m3ReviewSecret()}, http.StatusUnauthorized},
		{"over_max_range", m3ReviewSecret(), m3ReviewQuery(to.AddDate(-2, 0, 0), to, "day"), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()}, http.StatusBadRequest},
		{"inverted_range", m3ReviewSecret(), m3ReviewQuery(to, from, "day"), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()}, http.StatusBadRequest},
		{"invalid_bucket", m3ReviewSecret(), m3ReviewQuery(from, to, "hour"), map[string]string{m3ReviewSecretHeader: m3ReviewSecret()}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &m3ReviewWebRepository{}
			rec := m3ReviewGet(m3ReviewRouter(t, tc.secret, repo), m3ReviewWebPath+"?"+tc.query, tc.headers)
			// Existing internal authentication conventions may use either 401 or 403.
			if rec.Code != tc.want && !(tc.want == http.StatusUnauthorized && rec.Code == http.StatusForbidden) {
				t.Errorf("status=%d, want %d", rec.Code, tc.want)
			}
			if len(repo.calls) != 0 {
				t.Errorf("rejected request reached persistence: %+v", repo.calls)
			}
		})
	}
	for _, path := range []string{"/studio", "/realtime", "/geography"} {
		t.Run("no_producer"+path, func(t *testing.T) {
			repo := &m3ReviewWebRepository{}
			rec := m3ReviewGet(m3ReviewRouter(t, m3ReviewSecret(), repo), "/internal/v1/platform-admin/analytics"+path+"?"+validQuery, map[string]string{m3ReviewSecretHeader: m3ReviewSecret()})
			if rec.Code == http.StatusOK && strings.Contains(strings.Join(strings.Fields(rec.Body.String()), ""), `"availability":"available"`) {
				t.Errorf("%s invented a producer: %s", path, rec.Body.String())
			}
			if len(repo.calls) != 0 {
				t.Errorf("%s incorrectly borrowed the website producer", path)
			}
		})
	}
}
