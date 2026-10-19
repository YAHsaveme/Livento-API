package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func verifyBusinessGolden(t *testing.T, raw []byte) {
	t.Helper()
	path := filepath.Join("..", "..", "docs", "testdata", "platform-admin-business.golden.json")
	normalized := new(bytes.Buffer)
	if err := json.Indent(normalized, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("LIVENTO_028_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, normalized.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(bytes.TrimSpace(expected), bytes.TrimSpace(normalized.Bytes())) {
		t.Fatal("business HTTP differs from shared Web golden fixture")
	}
}

func businessID(kind, n int) string { return fmt.Sprintf("80000000-0000-4000-8%03d-%012d", kind, n) }
func wantBusinessUnknown(t *testing.T, out dashboard, id string) {
	t.Helper()
	m := valueOf(t, out, id)
	if m.Availability != "unknown" || m.Value != nil || m.Reason == nil || *m.Reason == "" {
		t.Fatalf("%s fabricated a value: %+v", id, m)
	}
}
func wantBusinessNear(t *testing.T, out dashboard, id string, want float64) {
	t.Helper()
	m := valueOf(t, out, id)
	if m.Availability != "available" || m.Value == nil || math.Abs(*m.Value-want) > 0.000001 {
		t.Fatalf("%s got %+v want %v", id, m, want)
	}
}

func verifyBusinessPostgres(t *testing.T, repo *pgRepository, admin *pgxpool.Pool) {
	ctx := context.Background()
	for n := 1; n <= 6; n++ {
		tenant, host, cfg, stream := businessID(1, n), businessID(2, n), businessID(3, n), businessID(4, n)
		execSQL(t, admin, `INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES($1,'PRIVATE_BUSINESS_NAME',$2,'10000000-0000-4000-8000-000000000099','2026-08-01T00:00:00Z')`, tenant, fmt.Sprintf("028b-%d", n))
		execSQL(t, admin, `INSERT INTO ai_hosts(id,tenant_id,name) VALUES($1,$2,'PRIVATE_BUSINESS_HOST')`, host, tenant)
		execSQL(t, admin, `INSERT INTO ai_host_configs(id,ai_host_id,tenant_id,version,status) VALUES($1,$2,$3,1,'active')`, cfg, host, tenant)
		execSQL(t, admin, `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,created_at) VALUES($1,$2,'facebook',$3,'2026-08-02T00:00:00Z')`, businessID(5, n), tenant, fmt.Sprintf("PRIVATE_BUSINESS_ACCOUNT_%d", n))
		execSQL(t, admin, `INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,platform_connection_id,status,scheduled_start_at,created_at) VALUES($1,$2,$3,$4,'PRIVATE_BUSINESS_STREAM','facebook',$5,$6,'ended','2026-08-03T00:00:00Z','2026-08-03T00:00:00Z')`, stream, tenant, host, cfg, fmt.Sprintf("PRIVATE_BUSINESS_ACCOUNT_%d", n), businessID(5, n))
		execSQL(t, admin, `INSERT INTO live_credit_ledger_entries(tenant_id,entry_kind,direction,amount_ms,idempotency_key,actor_id,reason_code,created_at) VALUES($1,'grant','credit',6000000,$2,'fixture','test_grant','2026-08-02T00:00:00Z')`, tenant, fmt.Sprintf("028b-grant-%d", n))
		execSQL(t, admin, `INSERT INTO live_credit_ledger_entries(tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,idempotency_key,created_at) VALUES($1,$2,$3,'g1','usage','debit',$4,$5,'2026-08-06T00:00:00Z')`, tenant, stream, fmt.Sprintf("PRIVATE_BUSINESS_RUNTIME_%d", n), n*600000, fmt.Sprintf("028b-usage-%d", n))
	}
	// A second business session, and a restarted generation of the FIRST
	// session. A restart must never count as the second live in the cohort.
	execSQL(t, admin, `INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,platform_connection_id,status,scheduled_start_at,created_at) VALUES($1,$2,$3,$4,'PRIVATE_SECOND_STREAM','facebook','PRIVATE_BUSINESS_ACCOUNT_1',$5,'ended','2026-08-05T00:00:00Z','2026-08-05T00:00:00Z')`, businessID(4, 7), businessID(1, 1), businessID(2, 1), businessID(3, 1), businessID(5, 1))
	media := func(tenant, stream int, generation, at string) {
		execSQL(t, admin, `INSERT INTO p0_media_sessions(tenant_id,stream_session_id,generation,runtime_session_id,state,media_evidence_id,first_broadcast_at,opening_turn_id,media_utterance_id,egress_id) VALUES($1,$2,$3,$4,'broadcast_evidenced',$5,$6,'PRIVATE_OPENING','PRIVATE_UTTERANCE','PRIVATE_EGRESS')`, businessID(1, tenant), businessID(4, stream), generation, fmt.Sprintf("PRIVATE_RUNTIME_%d_%s", stream, generation), fmt.Sprintf("PRIVATE_MEDIA_%d_%s", stream, generation), at)
	}
	terminal := func(tenant, stream int, generation, outcome, reason, phase, source, at string, live bool) {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("028b-%d-%s", stream, generation))))
		var failure any
		if phase == "failed" {
			failure = "control_lost"
		}
		execSQL(t, admin, `INSERT INTO ai_runtime_terminal_outcomes(tenant_id,stream_session_id,generation,runtime_session_id,terminal_record_id,record_hash,terminal_phase,reason_code,business_outcome,source,terminal_sequence,first_ai_broadcast,terminal_at,recorded_at,failure_class) VALUES($1,$2,$3,$4,'tr:'||$5,$5,$6,$7,$8,$9,1,$10,$11,$11,$12)`, businessID(1, tenant), businessID(4, stream), generation, fmt.Sprintf("PRIVATE_RUNTIME_%d_%s", stream, generation), hash, phase, reason, outcome, source, live, at, failure)
	}
	media(1, 1, "g1", "2026-08-03T00:00:00Z")
	media(1, 1, "g2", "2026-08-04T00:00:00Z")
	media(1, 7, "g1", "2026-08-05T00:00:00Z")
	media(2, 2, "g1", "2026-08-04T00:00:00Z")
	terminal(1, 1, "g1", "ENDED", "normal_end", "ended", "runtime", "2026-08-03T00:01:00Z", true)
	terminal(1, 7, "g1", "ENDED", "entitlement_exhausted", "ended", "runtime", "2026-08-05T00:03:00Z", true)
	terminal(2, 2, "g1", "FAILED", "execution_failed", "failed", "api_supervisor", "2026-08-04T00:05:00Z", true)
	terminal(3, 3, "g1", "CANCELED", "pre_live_cancel", "ended", "runtime", "2026-08-04T00:00:00Z", false)
	for _, item := range []struct {
		direction, at string
		ms            int
	}{{"credit", "2026-08-07T00:00:00Z", 300000}, {"debit", "2026-08-08T00:00:00Z", 120000}} {
		execSQL(t, admin, `INSERT INTO live_credit_ledger_entries(tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,idempotency_key,reason_code,created_at) VALUES($1,$2,'PRIVATE_RUNTIME','g1','adjustment',$3,$4,$5,'late_evidence_correction',$6)`, businessID(1, 1), businessID(4, 1), item.direction, item.ms, "028b-adjust-"+item.direction, item.at)
	}
	from := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	threshold := 65.0
	q := query{From: from, To: to, Limit: 25, LowBalanceThreshold: &threshold}
	read := func(q query) dashboard {
		t.Helper()
		out, e := repo.Dashboard(ctx, q, "local", fixtureNow)
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	out := read(q)
	assertDashboardMetricContract(t, out, false)
	// October moderation evidence cannot initialize a window ending in September.
	for _, id := range []string{"moderation_approved", "moderation_blocked", "moderation_rejected"} {
		wantBusinessUnknown(t, out, id)
	}
	wantValue(t, out, "live_credit_minutes_refunded", 5)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          // Credit 5; debit 2 is not returned credit.
	for id, want := range map[string]float64{"activation_workspaces": 6, "activation_facebook": 6, "activation_sessions": 6, "activation_first_live": 2, "activation_repeat_live_7d": 1, "live_success_rate": 50, "successful_lives": 2, "incident_rate_per_100_lives": 25, "live_duration_median_ms": 180000, "live_duration_p90_ms": 276000, "credit_granted_minutes": 600, "credit_usage_minutes_gross": 210, "credit_adjusted_minutes": 3, "live_credit_minutes_used": 207, "credit_utilization": 35, "low_balance_merchant_share": 50, "time_to_first_live_ms": 216000000} { // Median of 2d and 3d from workspace creation.
		wantBusinessNear(t, out, id, want)
	}
	wantBusinessNear(t, out, "top_five_minutes_share", 100*200.0/210)
	wantBusinessNear(t, out, "credit_exhaustion_share", 100.0/3)
	// MVP M2: an ENDED session whose execution recorded FAILED/CANCELED is
	// unreconciled, never failed; on-air is 1+3+5 exact-generation minutes.
	for id, want := range map[string]float64{"successful_sessions_count": 2, "failed_sessions_count": 0, "ai_live_hours_per_shop_week": 0.15 / 2 / (31.0 / 7), "shops_live_week4": 0} {
		wantBusinessNear(t, out, id, want)
	}
	wantWeekFourRetentionUnsupported(t, out)
	if len(out.TopMerchants) != 5 || out.TopMerchants[0].ID != businessID(1, 6) || out.TopMerchants[4].Minutes != 20 {
		t.Fatalf("top-five must use gross usage across all merchants, independent of page: %+v", out.TopMerchants)
	}
	q.Limit = 1
	q.Offset = 5
	paged := read(q)
	if len(paged.TopMerchants) != 5 {
		t.Fatal("merchant page changed concentration denominator")
	}
	q.Limit = 25
	q.Offset = 0
	q.LowBalanceThreshold = nil
	wantBusinessUnknown(t, read(q), "low_balance_merchant_share")
	zero := 0.0
	q.LowBalanceThreshold = &zero
	wantValue(t, read(q), "low_balance_merchant_share", 0)
	q.To = from.AddDate(0, 0, 5)
	wantBusinessUnknown(t, read(q), "activation_repeat_live_7d")
	q.To = to
	c := testConfig()
	c.CostInputs = map[string]string{"lemonslice_over_cap": "0.025", "llm": "0.025", "gpu": "0.025", "livekit": "0.025"}
	c.CreditPrice = "1"
	c.LowBalanceThreshold = "65"
	h := newHandler(c, repo, func() time.Time { return fixtureNow })
	w := request(h, "GET", adminPrefix+"dashboard?from=2026-08-01T00:00:00Z&to=2026-09-01T00:00:00Z&limit=25", adminToken(t, c))
	if w.Code != 200 {
		t.Fatalf("configured business HTTP %d %s", w.Code, w.Body.String())
	}
	var configured dashboard
	if e := json.Unmarshal(w.Body.Bytes(), &configured); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(w.Body.Bytes(), []byte("PRIVATE_")) {
		t.Fatal("business handler exposed raw identity/provider fields")
	}
	wantBusinessNear(t, configured, "estimated_cost_per_live_minute", .1)
	wantBusinessNear(t, configured, "estimated_cost_per_successful_live", 10.5)
	wantBusinessNear(t, configured, "estimated_margin", 186)
	assertDashboardMetricContract(t, configured, true)
	// Shared Web fixture generated by the actual authenticated HTTP handler.
	verifyBusinessGolden(t, w.Body.Bytes())
	// Known live with no evidence in the exact generation must not borrow the
	// earlier generation, infer zero duration, or silently shrink the cohort.
	terminal(1, 1, "g3", "ENDED", "normal_end", "ended", "runtime", "2026-08-25T00:00:00Z", true)
	broken := read(q)
	for _, id := range []string{"activation_first_live", "activation_repeat_live_7d", "time_to_first_live_ms", "live_duration_median_ms", "live_duration_p90_ms", "successful_sessions_count", "ai_live_hours_per_shop_week", "shops_live_week4"} {
		wantBusinessUnknown(t, broken, id)
	}
	wantWeekFourRetentionUnsupported(t, broken)
	// Values requiring attribution have no producer; they cannot become zero.
	for _, id := range []string{"orders", "gmv", "comment_to_order_conversion", "viewers_per_live", "comment_answered_rate"} {
		m := valueOf(t, out, id)
		if m.Availability != "unsupported" || m.Value != nil {
			t.Fatalf("unsupported attribution %s", id)
		}
	}
	for _, sql := range []string{`SELECT name FROM tenants`, `SELECT external_account_id FROM platform_connections`, `SELECT media_evidence_id FROM p0_media_sessions`, `SELECT tenant_id FROM live_credit_ledger_entries`, `UPDATE platform_admin_business_credits_v1 SET minutes=0`} {
		if _, e := repo.read.Exec(ctx, sql); e == nil {
			t.Fatalf("business reader escaped: %s", sql)
		}
	}
}
