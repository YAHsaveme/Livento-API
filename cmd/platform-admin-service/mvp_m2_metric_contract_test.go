package main

import (
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// MVP Milestone 2 (Revenue + Livestream Core) contract. Each row names the
// authoritative producer; "unsupported" rows must never become numbers.
var mvpM2Metrics = []struct{ metric, source, status string }{
	{"users_registered_active_inactive", "AdminOverview/platform_admin_customers_v1", "green"},
	{"shops_business_accounts", "AdminOverview/platform_admin_business_cohorts_v1", "green"},
	{"transactions_payment_success_failure", "AdminRevenue/platform_admin_revenue_v1", "green"},
	{"revenue_day_week_month_year_previous_period", "AdminRevenue/platform_admin_revenue_v1+paidEvidence", "green"},
	{"subscription_current_status", "AdminUsers/current_subscriptions", "green"},
	{"signup_to_first_paid", "AdminSignupPaymentFunnel", "green"},
	{"time_to_first_live_ms", "dashboard/platform_admin_business_cohorts_v1", "green"},
	// Core livestream metrics: measured from the restricted per-execution
	// projection (migration 000065), never from booked credit minutes.
	{"successful_sessions_count", "dashboard/platform_admin_business_executions_v1", "shipped"},
	{"failed_sessions_count", "dashboard/platform_admin_business_executions_v1", "shipped"},
	{"ai_live_hours_per_shop_week", "dashboard/platform_admin_business_executions_v1", "shipped"},
	{"shops_live_week4", "dashboard/platform_admin_business_cohorts_v1+platform_admin_business_executions_v1", "shipped"},
	{"live_retention_week4", "dashboard/platform_admin_business_cohorts_v1", "unsupported"},
	// No canonical trial enrollment/status producer exists.
	{"trial_to_paid_conversion", "none", "unsupported"},
	{"comment_answer_correctness_rate", "none", "unsupported"},
	{"request_volume", "none", "unsupported"},
	{"request_error_rate", "none", "unsupported"},
	{"request_latency_p95_ms", "none", "unsupported"},
	{"provider_cost_per_live_minute", "none", "unsupported"},
	{"sean_ellis_score", "none", "unsupported"},
	{"voice_score", "none", "unsupported"},
}

func TestMVPM2UnsupportedMetricsNeverNumeric(t *testing.T) {
	inCatalog := map[string]metricSpec{}
	for _, s := range catalog {
		inCatalog[s.id] = s
	}
	inFoundation := map[string]foundationSpec{}
	for _, s := range foundationSpecs {
		inFoundation[s.id] = s
	}
	for _, row := range mvpM2Metrics {
		if row.status != "unsupported" {
			continue
		}
		c, okC := inCatalog[row.metric]
		f, okF := inFoundation[row.metric]
		if !okC && !okF {
			t.Fatalf("M2 gap %s has no explicit producer-gap entry", row.metric)
		}
		if okC && (c.availability == "available" || c.reason == "") {
			t.Fatalf("M2 gap %s became measured in dashboard catalog: %+v", row.metric, c)
		}
		if okF && (f.status != "unsupported" || f.gap == "") {
			t.Fatalf("M2 gap %s lost its unsupported foundation status: %+v", row.metric, f)
		}
	}
}

// Shipped live metrics are measured per window by the dashboard route; the
// static catalogs only carry an unknown placeholder whose scope names the
// authoritative semantics. They must never fall back to "unsupported".
var mvpM2LiveSemantics = map[string]struct{ kind, source, scope string }{
	"successful_sessions_count":   {"observed", "platform_admin_business_executions_v1", "distinct_final_business_sessions_last_execution_ended_after_evidenced_broadcast"},
	"failed_sessions_count":       {"observed", "platform_admin_business_executions_v1", "distinct_final_business_sessions_last_execution_failed"},
	"ai_live_hours_per_shop_week": {"derived", "platform_admin_business_executions_v1", "exact_generation_first_evidenced_broadcast_to_terminal_per_live_shop_week"},
	"shops_live_week4":            {"derived", "platform_admin_business_cohorts_v1+platform_admin_business_executions_v1", "mature_first_live_cohort_shops_with_evidenced_broadcast_21d_to_28d"},
}

func TestMVPM2LiveCoreMetricsShipped(t *testing.T) {
	inCatalog := map[string]metricSpec{}
	for _, s := range catalog {
		inCatalog[s.id] = s
	}
	inFoundation := map[string]foundationSpec{}
	for _, s := range foundationSpecs {
		inFoundation[s.id] = s
	}
	shipped := 0
	for _, row := range mvpM2Metrics {
		if row.status != "shipped" {
			continue
		}
		shipped++
		want, ok := mvpM2LiveSemantics[row.metric]
		if !ok || !strings.HasSuffix(row.source, want.source) {
			t.Fatalf("shipped M2 metric %s has no authoritative semantics", row.metric)
		}
		c, okC := inCatalog[row.metric]
		if !okC || c.availability != "unknown" || c.reason == "" || strings.Contains(c.reason, "do_not_prove") ||
			strings.Contains(c.reason, "cannot_observe") || strings.Contains(c.reason, "no_complete") || strings.Contains(c.reason, "booked_credit") {
			t.Fatalf("M2 live metric %s still carries a producer-gap catalog entry: %+v", row.metric, c)
		}
		f, okF := inFoundation[row.metric]
		if !okF || f.status != "unknown" || f.kind != want.kind || f.source != want.source || f.route != "dashboard" ||
			f.scope != want.scope || !strings.Contains(f.gap, "served_by_dashboard_route") {
			t.Fatalf("M2 live metric %s foundation semantics: got %+v want %+v", row.metric, f, want)
		}
	}
	if shipped != len(mvpM2LiveSemantics) {
		t.Fatalf("shipped M2 live metrics %d, semantics %d", shipped, len(mvpM2LiveSemantics))
	}
}

func TestMVPM2RevenueTruthAndHCMBuckets(t *testing.T) {
	for _, clause := range []string{"r.status='paid'", "r.paid_at IS NOT NULL", "isfinite(r.paid_at)", "r.paid_at >= r.created_at", "r.amount_vnd>=1000", "r.currency='VND'"} {
		if !strings.Contains(paidEvidence, clause) {
			t.Fatalf("canonical paid evidence lost %q", clause)
		}
	}
	if businessTimeZone != "Asia/Ho_Chi_Minh" {
		t.Fatalf("business reporting time zone changed: %s", businessTimeZone)
	}
	raw, err := os.ReadFile("admin_v2_repository.go")
	if err != nil {
		t.Fatal(err)
	}
	// Postgres date_trunc('week') is ISO, so HCM weeks start on Monday.
	if !strings.Contains(string(raw), `date_trunc($4,r.paid_at AT TIME ZONE 'Asia/Ho_Chi_Minh') AT TIME ZONE 'Asia/Ho_Chi_Minh'`) ||
		!strings.Contains(string(raw), `WHERE `+"`+paidEvidence+`"+` AND r.paid_at >= $1`) {
		t.Fatal("revenue series no longer buckets canonical paid evidence in HCM")
	}
	now := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	for _, bucket := range []string{"day", "week", "month", "year"} {
		if err := validateBusinessQuery(businessQuery{From: now.AddDate(0, 0, -30), To: now, Bucket: bucket, Limit: 25}); err != nil {
			t.Fatalf("bucket %s rejected: %v", bucket, err)
		}
	}
	if validateBusinessQuery(businessQuery{From: now.AddDate(0, 0, -30), To: now, Bucket: "quarter", Limit: 25}) == nil {
		t.Fatal("unreviewed bucket accepted")
	}
}

func TestMVPM2PreviousPeriodKeepsUnknownDistinctFromZero(t *testing.T) {
	out := AdminRevenueResult{Transactions: 4, PaidCount: 2}
	finalizeRevenue(&out, 4000, 2, 1, 0)
	if out.PreviousPeriod.DeltaPercent.Value != nil || out.PreviousPeriod.DeltaPercent.Availability != "unknown" {
		t.Fatalf("zero previous revenue fabricated a percent change: %+v", out.PreviousPeriod)
	}
	if out.PaidRevenue.Value == nil || *out.PaidRevenue.Value != 4000 {
		t.Fatalf("paid revenue lost: %+v", out.PaidRevenue)
	}
}

func TestMVPM2TimeToFirstLiveShopCohort(t *testing.T) {
	median := float64((60 * time.Hour).Milliseconds())
	m := firstLiveLatency(6, 2, 0, &median)
	if m.ID != "time_to_first_live_ms" || m.Category != "live_quality" || m.Unit != "ms" || m.Availability != "available" ||
		m.Value == nil || *m.Value != median || m.Reason == nil || *m.Reason != "median_workspace_creation_to_first_evidenced_broadcast_not_yet_live_excluded" ||
		!reflect.DeepEqual(m.Breakdown, []breakdown{{"first_live", 2}, {"not_yet_live", 4}}) {
		t.Fatalf("first-live latency: %+v", m)
	}
	nan := math.NaN()
	negative := -1.0
	for name, tc := range map[string]struct {
		live, unmeasured float64
		median           *float64
		reason           string
	}{
		"coverage gap": {2, 1, &median, "cohort_first_broadcast_timestamp_coverage_incomplete"},
		"no converter": {0, 0, nil, "no_first_live_in_cohort"},
		"nan":          {2, 0, &nan, "no_first_live_in_cohort"},
		"negative":     {2, 0, &negative, "no_first_live_in_cohort"},
	} {
		m := firstLiveLatency(6, tc.live, tc.unmeasured, tc.median)
		if m.Availability != "unknown" || m.Value != nil || m.Reason == nil || *m.Reason != tc.reason || m.Breakdown != nil {
			t.Fatalf("%s fabricated latency: %+v", name, m)
		}
	}
}

func TestMVPM2MeasuredMetricReplacesCatalogSlot(t *testing.T) {
	base := []metric{missingMetric("a", "x", "count", "unknown", "r"), missingMetric("time_to_first_live_ms", "live_quality", "ms", "unknown", "r")}
	measured := firstLiveLatency(1, 1, 0, new(float64))
	got := mergeMetrics(base, []metric{measured, businessMissing("b", "count", "r")})
	if len(got) != 3 || got[0].ID != "a" || got[1].ID != "time_to_first_live_ms" || got[1].Availability != "available" || got[2].ID != "b" {
		t.Fatalf("merge must replace in place and append new IDs: %+v", got)
	}
}

func wantWeekFourRetentionUnsupported(t *testing.T, out dashboard) {
	t.Helper()
	m := valueOf(t, out, "live_retention_week4")
	if m.Category != "merchants" || m.Unit != "percent" || m.Availability != "unsupported" || m.Value != nil || m.Reason == nil || *m.Reason != "no_complete_week_four_live_cohort_followup_not_product_user_retention" || len(m.Breakdown) != 0 {
		t.Fatalf("week-four retention must remain unsupported/null with exact producer gap and no breakdown: %+v", m)
	}
}

func TestMVPM2WeekFourRetentionCatalog(t *testing.T) {
	for _, s := range catalog {
		if s.id == "live_retention_week4" {
			wantWeekFourRetentionUnsupported(t, dashboard{Metrics: []metric{missingMetric(s.id, s.category, s.unit, s.availability, s.reason)}})
			return
		}
	}
	t.Fatal("missing live_retention_week4")
}
