package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// MVP M2 live semantics on real PostgreSQL. The fixture lives in April-May
// 2026 so it cannot disturb the August business window, its golden, or the
// October/July fixtures of the other subtests.
//
//	successful session: final (ended/failed/canceled) business session whose
//	  LAST terminal execution is ENDED (normal/emergency/exhausted) and which
//	  reached an evidenced broadcast; counted once however many generations ran.
//	failed session: final business session whose LAST terminal execution FAILED.
//	AI live hours/shop/week: sum over terminal executions in the window of exact
//	  generation first evidenced broadcast -> terminal, divided by shops with an
//	  on-air execution and by window weeks. Never booked credit minutes.
//	week-4 retained shop: first qualifying live (cohorts_v1) in the window, cohort
//	  mature (first + 28d <= cutoff), with an evidenced broadcast start in
//	  [first + 21d, first + 28d).
func mvpM2ID(kind, n int) string { return fmt.Sprintf("82000000-0000-4000-8%03d-%012d", kind, n) }

func verifyMVPM2LivePostgres(t *testing.T, repo *pgRepository, admin *pgxpool.Pool) {
	ctx := context.Background()
	// Shops A=1, B=2, C=3, D=4, all created 2026-04-01.
	for n := 1; n <= 4; n++ {
		tenant := mvpM2ID(1, n)
		execSQL(t, admin, `INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES($1,'PRIVATE_M2_NAME',$2,'10000000-0000-4000-8000-000000000099','2026-04-01T00:00:00Z')`, tenant, fmt.Sprintf("m2-live-%d", n))
		execSQL(t, admin, `INSERT INTO ai_hosts(id,tenant_id,name) VALUES($1,$2,'PRIVATE_M2_HOST')`, mvpM2ID(2, n), tenant)
		execSQL(t, admin, `INSERT INTO ai_host_configs(id,ai_host_id,tenant_id,version,status) VALUES($1,$2,$3,1,'active')`, mvpM2ID(3, n), mvpM2ID(2, n), tenant)
		execSQL(t, admin, `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,created_at) VALUES($1,$2,'facebook',$3,'2026-04-01T01:00:00Z')`, mvpM2ID(5, n), tenant, fmt.Sprintf("PRIVATE_M2_ACCOUNT_%d", n))
	}
	session := func(shop, n int, status, at string) {
		execSQL(t, admin, `INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,platform_connection_id,status,scheduled_start_at,created_at) VALUES($1,$2,$3,$4,'PRIVATE_M2_TITLE','facebook',$5,$6,$7,$8,$8)`,
			mvpM2ID(4, n), mvpM2ID(1, shop), mvpM2ID(2, shop), mvpM2ID(3, shop), fmt.Sprintf("PRIVATE_M2_ACCOUNT_%d", shop), mvpM2ID(5, shop), status, at)
	}
	media := func(shop, n int, generation, at string) {
		execSQL(t, admin, `INSERT INTO p0_media_sessions(tenant_id,stream_session_id,generation,runtime_session_id,state,media_evidence_id,first_broadcast_at,opening_turn_id,media_utterance_id,egress_id) VALUES($1,$2,$3,$4,'broadcast_evidenced',$5,$6,'PRIVATE_M2_OPENING','PRIVATE_M2_UTTERANCE','PRIVATE_M2_EGRESS')`,
			mvpM2ID(1, shop), mvpM2ID(4, n), generation, fmt.Sprintf("PRIVATE_M2_RUNTIME_%d_%s", n, generation), fmt.Sprintf("PRIVATE_M2_MEDIA_%d_%s", n, generation), at)
	}
	terminal := func(shop, n int, generation, outcome, reason, phase, at string, live bool) {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("m2-live-%d-%s", n, generation))))
		var failure any
		if phase == "failed" {
			failure = "control_lost"
		}
		execSQL(t, admin, `INSERT INTO ai_runtime_terminal_outcomes(tenant_id,stream_session_id,generation,runtime_session_id,terminal_record_id,record_hash,terminal_phase,reason_code,business_outcome,source,terminal_sequence,first_ai_broadcast,terminal_at,recorded_at,failure_class) VALUES($1,$2,$3,$4,'tr:'||$5,$5,$6,$7,$8,'runtime',1,$9,$10,$10,$11)`,
			mvpM2ID(1, shop), mvpM2ID(4, n), generation, fmt.Sprintf("PRIVATE_M2_RUNTIME_%d_%s", n, generation), hash, phase, reason, outcome, live, at, failure)
	}
	// Shop A: session 1 fails on g1 then a restart (g2) ends normally -> ONE
	// successful session, NOT also a failed one. On-air 0.5h + 1h.
	session(1, 1, "ended", "2026-04-02T00:00:00Z")
	media(1, 1, "g1", "2026-04-02T00:00:00Z")
	terminal(1, 1, "g1", "FAILED", "execution_failed", "failed", "2026-04-02T00:30:00Z", true)
	media(1, 1, "g2", "2026-04-02T01:00:00Z")
	terminal(1, 1, "g2", "ENDED", "normal_end", "ended", "2026-04-02T02:00:00Z", true)
	// Shop A: a live starting exactly first+21d (inclusive bound) -> retained. 1h.
	session(1, 2, "ended", "2026-04-23T00:00:00Z")
	media(1, 2, "g1", "2026-04-23T00:00:00Z")
	terminal(1, 2, "g1", "ENDED", "normal_end", "ended", "2026-04-23T01:00:00Z", true)
	// Shop B: first live fails (2h on air) -> one failed session.
	session(2, 3, "failed", "2026-04-03T00:00:00Z")
	media(2, 3, "g1", "2026-04-03T00:00:00Z")
	terminal(2, 3, "g1", "FAILED", "execution_failed", "failed", "2026-04-03T02:00:00Z", true)
	// Shop B: a live exactly at first+28d (exclusive bound) and one on day 32:
	// both successful, neither retains B for week four. 0.5h each.
	session(2, 4, "ended", "2026-05-01T00:00:00Z")
	media(2, 4, "g1", "2026-05-01T00:00:00Z")
	terminal(2, 4, "g1", "ENDED", "merchant_emergency_end", "ended", "2026-05-01T00:30:00Z", true)
	session(2, 5, "ended", "2026-05-05T00:00:00Z")
	media(2, 5, "g1", "2026-05-05T00:00:00Z")
	terminal(2, 5, "g1", "ENDED", "entitlement_exhausted", "ended", "2026-05-05T00:30:00Z", true)
	// Shop C never airs: a pre-live cancel and an ENDED execution that never
	// broadcast are final but neither successful nor failed.
	session(3, 6, "canceled", "2026-04-05T00:00:00Z")
	terminal(3, 6, "g1", "CANCELED", "pre_live_cancel", "ended", "2026-04-05T00:10:00Z", false)
	session(3, 7, "ended", "2026-04-06T00:00:00Z")
	terminal(3, 7, "g1", "ENDED", "normal_end", "ended", "2026-04-06T00:10:00Z", false)
	// Shop D: first live 05-20 is immature at the 06-01 cutoff (excluded from
	// the week-four denominator). 1h. A second session is still live after a
	// failed generation: not final, so not a failed session, but its executed
	// on-air time (10m) is real AI live time.
	session(4, 8, "ended", "2026-05-20T00:00:00Z")
	media(4, 8, "g1", "2026-05-20T00:00:00Z")
	terminal(4, 8, "g1", "ENDED", "normal_end", "ended", "2026-05-20T01:00:00Z", true)
	session(4, 9, "live", "2026-05-25T00:00:00Z")
	media(4, 9, "g1", "2026-05-25T00:00:00Z")
	terminal(4, 9, "g1", "FAILED", "execution_failed", "failed", "2026-05-25T00:10:00Z", true)

	from := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	read := func(from, to time.Time) dashboard {
		t.Helper()
		out, err := repo.Dashboard(ctx, query{From: from, To: to, Limit: 25}, "local", fixtureNow)
		if err != nil {
			t.Fatal(err)
		}
		assertDashboardMetricContract(t, out, false)
		return out
	}
	breakdownOf := func(m metric) map[string]float64 {
		got := map[string]float64{}
		for _, b := range m.Breakdown {
			got[b.Reason] = b.Value
		}
		return got
	}
	out := read(from, to)
	wantBusinessNear(t, out, "successful_sessions_count", 5) // A1, A2, B4, B5, D8
	wantBusinessNear(t, out, "failed_sessions_count", 1)     // B3 only
	if got := breakdownOf(valueOf(t, out, "successful_sessions_count")); fmt.Sprint(got) != fmt.Sprint(map[string]float64{
		"successful": 5, "failed": 1, "canceled": 1, "ended_without_broadcast": 1, "not_final": 1,
	}) {
		t.Fatalf("final business session classification: %v", got)
	}
	// 6.5h + 10m on air, over shops A, B, D, over 61/7 weeks = 140/549.
	wantBusinessNear(t, out, "ai_live_hours_per_shop_week", 140.0/549)
	if got := breakdownOf(valueOf(t, out, "ai_live_hours_per_shop_week")); got["live_shops"] != 3 || fmt.Sprintf("%.6f", got["on_air_hours"]) != fmt.Sprintf("%.6f", 20.0/3) {
		t.Fatalf("live hours must sum exact on-air time over shops that aired: %v", got)
	}
	wantBusinessNear(t, out, "shops_live_week4", 1)      // A retained, B not
	wantBusinessNear(t, out, "live_retention_week4", 50) // over mature A, B
	if got := breakdownOf(valueOf(t, out, "live_retention_week4")); fmt.Sprint(got) != fmt.Sprint(map[string]float64{
		"retained": 1, "not_retained": 1, "immature": 1,
	}) {
		t.Fatalf("week-four cohort must exclude immature shops explicitly: %v", got)
	}

	// An empty window is unknown with a reason, never a fabricated zero.
	empty := read(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC))
	for _, id := range []string{"successful_sessions_count", "failed_sessions_count", "ai_live_hours_per_shop_week", "shops_live_week4", "live_retention_week4"} {
		wantBusinessUnknown(t, empty, id)
	}

	// The HTTP surface carries no source identity, provider handle or name.
	c := testConfig()
	h := newHandler(c, repo, func() time.Time { return fixtureNow })
	// Dashboard is bounded to 31 days. Keep the 61-day repository proof above,
	// and exercise both months over HTTP with valid, non-overlapping windows.
	for _, month := range []struct {
		from, to   string
		successful float64
	}{
		{"2026-04-01", "2026-05-01", 2},
		{"2026-05-01", "2026-06-01", 3},
	} {
		w := request(h, "GET", adminPrefix+"dashboard?from="+month.from+"T00:00:00Z&to="+month.to+"T00:00:00Z&limit=25", adminToken(t, c))
		if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE_")) {
			t.Fatalf("M2 live HTTP %d leaked private fields", w.Code)
		}
		var viaHTTP dashboard
		if err := json.Unmarshal(w.Body.Bytes(), &viaHTTP); err != nil {
			t.Fatal(err)
		}
		wantBusinessNear(t, viaHTTP, "successful_sessions_count", month.successful)
	}

	// The reader sees only the allowed projection columns and cannot write it.
	rows, err := repo.read.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema='public' AND table_name='platform_admin_business_executions_v1'`)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"merchant_id": true, "business_session_id": true, "observed_at": true, "outcome": true, "reason": true,
		"reached_live": true, "session_final": true, "on_air_started_at": true, "on_air_ms": true}
	seen := map[string]bool{}
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			t.Fatal(err)
		}
		if !allowed[col] {
			t.Fatalf("M2 projection exposes column %s", col)
		}
		seen[col] = true
	}
	rows.Close()
	for _, col := range []string{"merchant_id", "business_session_id", "observed_at", "outcome", "reached_live", "session_final", "on_air_started_at", "on_air_ms"} {
		if !seen[col] {
			t.Fatalf("M2 projection missing column %s", col)
		}
	}
	for _, sql := range []string{`UPDATE platform_admin_business_executions_v1 SET on_air_ms=0`, `SELECT runtime_session_id FROM ai_runtime_terminal_outcomes`, `SELECT title FROM stream_sessions`} {
		if _, e := repo.read.Exec(ctx, sql); e == nil {
			t.Fatalf("M2 reader escaped: %s", sql)
		}
	}

	// Exact-generation coverage gap: a later live with no media evidence makes
	// on-air time and success unprovable; it must not be borrowed or zeroed.
	// Failure needs no broadcast evidence and stays measured.
	session(1, 10, "ended", "2026-05-10T00:00:00Z")
	terminal(1, 10, "g1", "ENDED", "normal_end", "ended", "2026-05-10T01:00:00Z", true)
	broken := read(from, to)
	for _, id := range []string{"successful_sessions_count", "ai_live_hours_per_shop_week", "shops_live_week4", "live_retention_week4"} {
		wantBusinessUnknown(t, broken, id)
	}
	wantBusinessNear(t, broken, "failed_sessions_count", 1)

	// Finality is global, before the requested window: an earlier ENDED
	// generation cannot count even when the later ENDED terminal is outside it.
	session(1, 11, "ended", "2026-04-10T00:00:00Z")
	terminal(1, 11, "g1", "ENDED", "normal_end", "ended", "2026-04-10T01:00:00Z", false)
	terminal(1, 11, "g2", "ENDED", "normal_end", "ended", "2026-06-02T01:00:00Z", false)
	// With tied terminal times, neither generation has proven finality.
	session(2, 12, "ended", "2026-04-11T00:00:00Z")
	terminal(2, 12, "g1", "ENDED", "normal_end", "ended", "2026-04-11T01:00:00Z", false)
	terminal(2, 12, "g2", "ENDED", "normal_end", "ended", "2026-04-11T01:00:00Z", false)
	for _, tc := range []struct {
		shop, session     int
		from, to, outcome string
	}{
		{1, 11, "2026-04-01", "2026-05-01", "OPEN"},
		{1, 11, "2026-06-01", "2026-06-03", "ENDED"},
		{2, 12, "2026-04-01", "2026-05-01", "OPEN"},
		// Later terminals of other sessions/tenants must not suppress these.
		{1, 2, "2026-04-01", "2026-05-01", "ENDED"},
		{2, 3, "2026-04-01", "2026-05-01", "FAILED"},
	} {
		var count, matching int
		if err := repo.read.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE outcome=$5)
			FROM public.platform_admin_business_executions_v1
			WHERE merchant_id=$1 AND business_session_id=$2 AND observed_at >= $3::timestamptz AND observed_at < $4::timestamptz`,
			mvpM2ID(1, tc.shop), mvpM2ID(4, tc.session), tc.from, tc.to, tc.outcome).Scan(&count, &matching); err != nil {
			t.Fatal(err)
		}
		if count == 0 || matching != count {
			t.Fatalf("session %d finality in [%s,%s): %d of %d are %s", tc.session, tc.from, tc.to, matching, count, tc.outcome)
		}
	}
}
