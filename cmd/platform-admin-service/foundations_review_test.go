package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// This approved set is independent of the implementation and generated inventory.
var wave5FoundationIDs = strings.Fields(`
website_users website_sessions website_session_frequency website_returning_visitors
website_engagement website_realtime website_acquisition website_to_signup_conversion
studio_users studio_sessions studio_engagement studio_session_frequency studio_retention_d7
studio_realtime studio_active_shops website_geo_coverage studio_geo_coverage
livestream_concurrency successful_sessions_count failed_sessions_count ai_live_hours_per_shop_week
time_to_first_live_ms comment_answer_correctness_rate shops_live_week4 live_retention_week4
trial_paid_status trial_to_paid_conversion provider_cost_per_live_minute configured_provider_rate_per_minute
sean_ellis_score voice_score request_volume request_error_rate request_latency_p95_ms dependency_health
queue_delivery_drop_rate service_saturation service_freshness website_source_freshness studio_source_freshness
llm_error_rate tts_error_rate lemonslice_error_rate slo_error_budget
`)

func TestWave5ReviewFoundationExactIDs(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	c := testConfig()
	h := newHandler(c, &stubRepository{}, func() time.Time { return now })
	w := request(h, http.MethodGet, adminPrefix+"data-quality", adminToken(t, c))
	if w.Code != 200 {
		t.Fatalf("status=%d", w.Code)
	}
	var report foundationQualityReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(report.MetricCatalog))
	seen := map[string]bool{}
	for _, m := range report.MetricCatalog {
		if seen[m.ID] {
			t.Errorf("duplicate foundation ID %s", m.ID)
		}
		seen[m.ID] = true
		got = append(got, m.ID)
	}
	want := append([]string(nil), wave5FoundationIDs...)
	sort.Strings(got)
	sort.Strings(want)
	if len(want) != 44 || !reflect.DeepEqual(got, want) {
		t.Errorf("exact approved 44 IDs: got %d %v; want %v", len(got), got, want)
	}
	m := foundationByID(t, report, "live_retention_week4")
	// MVP M2: week-four live retention is measured per window by the dashboard
	// route from the restricted execution projection; this catalog only points
	// there and never carries a value of its own.
	if m.Availability != "unknown" || m.Value != nil || m.MeasurementKind != "derived" ||
		m.Source != "platform_admin_business_cohorts_v1+platform_admin_business_executions_v1" || m.SourceRoute != adminPrefix+"dashboard" ||
		m.CoverageScope != "mature_first_live_cohort_share_with_evidenced_broadcast_21d_to_28d" ||
		!strings.Contains(m.ProducerGap, "served_by_dashboard_route") ||
		m.Reason == nil || *m.Reason != m.ProducerGap || !reflect.DeepEqual(m.BlockedCards, []string{m.ID}) {
		t.Fatalf("live week-four evidence misrepresented: %+v", m)
	}
}

func TestWave5ReviewBrowserClockSkew(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		skew  time.Duration
		valid bool
	}{
		{"now", 0, true}, {"59s", 59 * time.Second, true}, {"1m", time.Minute, true}, {"over1m", time.Minute + time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(tc.skew).Format(time.RFC3339Nano)}}
			_, err := parseAnalyticsBrowserQuery(v, now)
			if (err == nil) != tc.valid {
				t.Fatalf("skew=%s err=%v", tc.skew, err)
			}
		})
	}
}
