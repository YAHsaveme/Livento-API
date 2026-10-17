package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

var fixtureNow = time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)

const fixtureQuery = "?from=2026-10-05T00:00:00Z&to=2026-10-06T00:00:00Z&limit=1&offset=0"

func testPool(t *testing.T, key string) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skip("run scripts/test-platform-admin-postgres.sh for mandatory real PostgreSQL proof")
	}
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() != "127.0.0.1" || u.Path != "/livento_028_verify" {
		t.Fatal("028 tests require isolated loopback livento_028_verify database")
	}
	p, e := pgxpool.New(context.Background(), raw)
	if e != nil {
		t.Fatal("test pool configuration invalid")
	}
	t.Cleanup(p.Close)
	return p
}
func testPGRepo(t *testing.T) (*pgRepository, *pgxpool.Pool) {
	t.Helper()
	admin := testPool(t, "LIVENTO_028_TEST_DATABASE_URL")
	repo := &pgRepository{read: testPool(t, "LIVENTO_028_TEST_READ_DATABASE_URL"), audit: testPool(t, "LIVENTO_028_TEST_AUDIT_DATABASE_URL")}
	if e := repo.validateRoles(context.Background()); e != nil {
		t.Fatal(e)
	}
	pgTestSessions = repo
	t.Cleanup(func() { pgTestSessions = nil })
	return repo, admin
}
func execSQL(t *testing.T, p *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, e := p.Exec(context.Background(), sql, args...); e != nil {
		t.Fatalf("fixture statement failed: %v", e)
	}
}
func valueOf(t *testing.T, out dashboard, id string) metric {
	t.Helper()
	for _, m := range out.Metrics {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("missing metric %s", id)
	return metric{}
}
func wantValue(t *testing.T, out dashboard, id string, value float64) {
	t.Helper()
	m := valueOf(t, out, id)
	if m.Availability != "available" || m.Value == nil || *m.Value != value {
		t.Fatalf("%s got %+v want %v", id, m, value)
	}
}
func seedPG(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	// Fixture identities and dates are stable so the exact real HTTP response
	// can also be checked by Web without mocked JSON drift.
	execSQL(t, p, `INSERT INTO users (id,email,password_hash) VALUES ('10000000-0000-4000-8000-000000000099','opaque-fixture@invalid.test','fixture')`)
	for _, n := range []string{"1", "2"} {
		tenant := "10000000-0000-4000-8000-00000000000" + n
		host := "20000000-0000-4000-8000-00000000000" + n
		cfg := "30000000-0000-4000-8000-00000000000" + n
		execSQL(t, p, `INSERT INTO tenants (id,name,slug,created_by) VALUES ($1,'PRIVATE_MERCHANT_NAME',$2,'10000000-0000-4000-8000-000000000099')`, tenant, "028-"+n)
		execSQL(t, p, `INSERT INTO ai_hosts (id,tenant_id,name) VALUES ($1,$2,'PRIVATE_HOST_NAME')`, host, tenant)
		execSQL(t, p, `INSERT INTO ai_host_configs (id,ai_host_id,tenant_id,version,status) VALUES ($1,$2,$3,1,'active')`, cfg, host, tenant)
		stream := "40000000-0000-4000-8000-00000000000" + n
		execSQL(t, p, `INSERT INTO stream_sessions (id,tenant_id,ai_host_id,ai_host_config_id,title,platform_account_id,status,scheduled_start_at,created_at,metadata) VALUES ($1,$2,$3,$4,'PRIVATE_STREAM_TITLE','PRIVATE_ACCOUNT','live','2026-10-05T01:00:00Z','2026-10-05T01:00:00Z','{"token":"PRIVATE_PROVIDER_TOKEN","url":"https://private-provider.invalid"}')`, stream, tenant, host, cfg)
		execSQL(t, p, `INSERT INTO ai_runtime_sessions (tenant_id,stream_session_id,ai_host_id,ai_host_config_id,runtime_session_id,idempotency_key,request_hash,status,metadata) VALUES ($1,$2,$3,$4,$5,$5,repeat('a',64),'active','{"execution_generation":"current"}')`, tenant, stream, host, cfg, "runtime-"+n)
		phase, reason, outcome, source := "ended", "normal_end", "ENDED", "runtime"
		var failure any
		if n == "2" {
			phase, reason, outcome, source = "failed", "execution_failed", "FAILED", "api_supervisor"
			failure = "control_lost"
		}
		execSQL(t, p, `INSERT INTO ai_runtime_terminal_outcomes (tenant_id,stream_session_id,generation,runtime_session_id,terminal_record_id,record_hash,terminal_phase,reason_code,failure_class,business_outcome,source,terminal_sequence,first_ai_broadcast,terminal_at,recorded_at) VALUES ($1,$2,'current',$3,'tr:'||repeat($4,64),repeat($4,64),$5,$6,$7,$8,$9,1,true,'2026-10-05T02:00:00Z','2026-10-05T02:00:00Z')`, tenant, stream, "runtime-"+n, n, phase, reason, failure, outcome, source)
		execSQL(t, p, `INSERT INTO live_credit_ledger_entries (tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,idempotency_key,created_at) VALUES ($1,$2,$3,'current','usage','debit',120000,$4,'2026-10-05T02:00:00Z')`, tenant, stream, "runtime-"+n, "usage-"+n)
	}
	execSQL(t, p, `INSERT INTO live_credit_ledger_entries (tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,reason_code,idempotency_key,created_at) VALUES ('10000000-0000-4000-8000-000000000002','40000000-0000-4000-8000-000000000002','runtime-2','current','adjustment','credit',60000,'late_evidence_correction','correction','2026-10-05T03:00:00Z')`)
	execSQL(t, p, `INSERT INTO moderation_queue_items (id,tenant_id,source_type,subject_type,content_hash,content_text) VALUES ('50000000-0000-4000-8000-000000000001','10000000-0000-4000-8000-000000000001','chat_message','comment',repeat('a',64),'PRIVATE_VIEWER_COMMENT')`)
	execSQL(t, p, `INSERT INTO moderation_queue_events (tenant_id,item_id,event_type,to_status,occurred_at) VALUES ('10000000-0000-4000-8000-000000000001','50000000-0000-4000-8000-000000000001','decision','approved','2026-10-05T01:30:00Z')`)
	// Moderation: manual approval (pending creation + decision, item ...01), automatic block (B), automatic
	// approval (C) persisted as automated 'created' events, plus an automatic approval later manually rejected (D).
	for _, it := range []string{"50000000-0000-4000-8000-000000000002", "50000000-0000-4000-8000-000000000003", "50000000-0000-4000-8000-000000000004"} {
		execSQL(t, p, `INSERT INTO moderation_queue_items (id,tenant_id,source_type,subject_type,content_hash,content_text) VALUES ($1,'10000000-0000-4000-8000-000000000001','chat_message','comment',repeat('b',64),'PRIVATE_VIEWER_COMMENT')`, it)
	}
	execSQL(t, p, `INSERT INTO moderation_queue_events (tenant_id,item_id,event_type,to_status,occurred_at) VALUES ('10000000-0000-4000-8000-000000000001','50000000-0000-4000-8000-000000000001','created','pending','2026-10-05T01:29:00Z')`)
	for _, ev := range [][2]string{{"50000000-0000-4000-8000-000000000002", "blocked"}, {"50000000-0000-4000-8000-000000000003", "approved"}, {"50000000-0000-4000-8000-000000000004", "approved"}} {
		execSQL(t, p, `INSERT INTO moderation_queue_events (tenant_id,item_id,event_type,to_status,metadata,occurred_at) VALUES ('10000000-0000-4000-8000-000000000001',$1,'created',$2,'{"automated":true}','2026-10-05T01:31:00Z')`, ev[0], ev[1])
	}
	execSQL(t, p, `INSERT INTO moderation_queue_events (tenant_id,item_id,event_type,to_status,occurred_at) VALUES ('10000000-0000-4000-8000-000000000001','50000000-0000-4000-8000-000000000004','decision','rejected','2026-10-05T01:32:00Z')`)
	// Historical outcome cannot make the restarted live session divergent.
	execSQL(t, p, `UPDATE ai_runtime_sessions SET metadata='{"execution_generation":"restarted"}' WHERE tenant_id='10000000-0000-4000-8000-000000000001'`)
	execSQL(t, p, `UPDATE stream_sessions SET status='failed' WHERE id='40000000-0000-4000-8000-000000000002'`)
	execSQL(t, p, `INSERT INTO session_egress_ledger (tenant_id,stream_session_id,egress_id,state) VALUES ('10000000-0000-4000-8000-000000000002','40000000-0000-4000-8000-000000000002','PRIVATE_EGRESS_ID','stop_pending')`)
}
func TestPlatformAdminPostgres(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	q := query{From: fixtureNow.Add(-24 * time.Hour), To: fixtureNow, Limit: 1}
	empty, e := repo.Dashboard(ctx, q, "local", fixtureNow)
	if e != nil {
		t.Fatal(e)
	}
	assertDashboardMetricContract(t, empty, false)
	wantBusinessUnknown(t, empty, "live_credit_minutes_refunded")
	for _, id := range []string{"terminal_ended", "terminal_failed", "live_credit_minutes_used", "live_credit_adjustments", "moderation_approved"} {
		m := valueOf(t, empty, id)
		if m.Availability != "unknown" || m.Value != nil {
			t.Fatalf("empty evidence faked zero %s", id)
		}
	}
	seedPG(t, admin)
	c := testConfig()
	c.CostInputs = map[string]string{"lemonslice_over_cap": "0", "llm": "0.0125"} // zero=available, unset=unknown
	h := newHandler(c, repo, func() time.Time { return fixtureNow })
	var auditedBefore int // other tests (gateway) share this database and audit the same query
	if e := admin.QueryRow(ctx, `SELECT count(*) FROM platform_admin_audit WHERE subject_id=$1 AND route='dashboard' AND outcome='allowed' AND window_from=$2 AND window_to=$3 AND page_limit=1 AND page_offset=0`, operatorSubject, q.From, q.To).Scan(&auditedBefore); e != nil {
		t.Fatal(e)
	}
	w := request(h, "GET", adminPrefix+"dashboard"+fixtureQuery, adminToken(t, c))
	if w.Code != 200 {
		t.Fatalf("real HTTP: %d %s", w.Code, w.Body.String())
	}
	var out dashboard
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
		t.Fatal(e)
	}
	for id, value := range map[string]float64{"live_sessions_now": 1, "terminal_ended": 1, "terminal_failed": 1, "control_lost": 1, "runtime_lost": 0, "supervisor_interventions": 1, "business_terminal_divergence": 0, "orphan_egress_count": 1, "active_merchants": 2, "live_credit_minutes_used": 3, "live_credit_adjustments": 1, "moderation_approved": 2, "moderation_blocked": 1, "moderation_rejected": 1} {
		wantValue(t, out, id, value)
	}
	assertDashboardMetricContract(t, out, true)
	wantValue(t, out, "live_credit_minutes_refunded", 1)
	if m := valueOf(t, out, "live_credit_minutes_refunded"); *m.Reason != "recorded_adjustment_credits_not_cash_refunds" {
		t.Fatalf("adjustment provenance lost: %+v", m)
	}
	if len(out.Merchants.Items) != 1 || out.Merchants.Items[0].ID != "10000000-0000-4000-8000-000000000001" || !out.Merchants.HasMore {
		t.Fatal("cross-tenant stable pagination incorrect")
	}
	q.Offset = 1
	second, e := repo.Dashboard(ctx, q, "local", fixtureNow)
	if e != nil || len(second.Merchants.Items) != 1 || second.Merchants.Items[0].ID != "10000000-0000-4000-8000-000000000002" || second.Merchants.HasMore {
		t.Fatal("page2 incorrect")
	}
	for _, m := range out.Metrics {
		if m.Availability != "available" && (m.Value != nil || m.Reason == nil || *m.Reason == "") {
			t.Fatalf("unavailable metric invalid %s", m.ID)
		}
	}
	for _, raw := range []string{"PRIVATE_", "private-provider.invalid", "opaque-fixture@", "token", "runtime-", "egress_id", "content_text"} {
		if strings.Contains(w.Body.String(), raw) {
			t.Fatalf("response leaked %s", raw)
		}
	}
	var audited int
	if e := admin.QueryRow(ctx, `SELECT count(*) FROM platform_admin_audit WHERE subject_id=$1 AND route='dashboard' AND outcome='allowed' AND window_from=$2 AND window_to=$3 AND page_limit=1 AND page_offset=0`, operatorSubject, q.From, q.To).Scan(&audited); e != nil || audited != auditedBefore+1 {
		t.Fatal("normalized read audit missing")
	}
	// Generate/verify this exact handler response, never a manually built mock.
	golden := filepath.Join("..", "..", "docs", "testdata", "platform-admin-dashboard.golden.json")
	normalized := new(bytes.Buffer)
	if e := json.Indent(normalized, w.Body.Bytes(), "", "  "); e != nil {
		t.Fatal(e)
	}
	if os.Getenv("LIVENTO_028_UPDATE_GOLDEN") == "1" {
		if e := os.MkdirAll(filepath.Dir(golden), 0755); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(golden, normalized.Bytes(), 0644); e != nil {
			t.Fatal(e)
		}
	}
	expected, e := os.ReadFile(golden)
	if e != nil || !bytes.Equal(bytes.TrimSpace(expected), bytes.TrimSpace(normalized.Bytes())) {
		t.Fatal("real HTTP response differs from shared Web golden fixture")
	}
	t.Run("roles_cannot_escape", func(t *testing.T) {
		for _, sql := range []string{`SELECT title FROM stream_sessions`, `SELECT * FROM ai_runtime_terminal_outcomes`, `SELECT amount_ms FROM live_credit_ledger_entries`, `INSERT INTO stream_sessions DEFAULT VALUES`, `UPDATE stream_sessions SET title='bad'`, `SELECT * FROM platform_admin_audit`, `SELECT * FROM ai_runtime_terminal_bind('x','x')`, `SELECT * FROM live_credit_bind_v1('x')`} {
			if _, e := repo.read.Exec(ctx, sql); e == nil {
				t.Fatalf("reader escaped: %s", sql)
			}
		}
		var owner string
		if e := admin.QueryRow(ctx, `SELECT 'platform_admin_view_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&owner); e != nil {
			t.Fatal(e)
		}
		if _, e := repo.read.Exec(ctx, `SET ROLE `+owner); e == nil {
			t.Fatal("reader can SET ROLE aggregate owner")
		}
		for _, sql := range []string{`SELECT * FROM platform_admin_audit`, `UPDATE platform_admin_audit SET outcome='allowed'`, `DELETE FROM platform_admin_audit`, `TRUNCATE platform_admin_audit`, `SELECT * FROM platform_admin_snapshot_v1`, `SELECT title FROM stream_sessions`} {
			if _, e := repo.audit.Exec(ctx, sql); e == nil {
				t.Fatalf("auditor escaped: %s", sql)
			}
		}
		for _, sql := range []string{`UPDATE platform_admin_audit SET outcome='allowed'`, `DELETE FROM platform_admin_audit`, `TRUNCATE platform_admin_audit`} {
			if _, e := admin.Exec(ctx, sql); e == nil {
				t.Fatal("append-only audit trigger failed")
			}
		}
		// The startup validator also checks column-level grants and indirect membership.
		execSQL(t, admin, `GRANT SELECT (title) ON stream_sessions TO platform_admin_test_reader`)
		if e := repo.validateRoles(ctx); e == nil {
			t.Fatal("broad reader grant accepted")
		}
		execSQL(t, admin, `REVOKE SELECT (title) ON stream_sessions FROM platform_admin_test_reader`)
		execSQL(t, admin, `GRANT SELECT ON users TO platform_admin_test_auditor`)
		if e := repo.validateRoles(ctx); e == nil {
			t.Fatal("audit read grant accepted")
		}
		execSQL(t, admin, `REVOKE SELECT ON users FROM platform_admin_test_auditor`)
		if e := repo.validateRoles(ctx); e != nil {
			t.Fatal(e)
		}
	})
	t.Run("anonymous_flood_bounded", func(t *testing.T) {
		clock := fixtureNow
		fh := newHandler(c, repo, func() time.Time { return clock })
		sum := func() (rows, events int) {
			if e := admin.QueryRow(ctx, `SELECT count(*), coalesce(sum(event_count),0) FROM platform_admin_audit WHERE subject_id IS NULL AND outcome IN ('denied','denied_summary')`).Scan(&rows, &events); e != nil {
				t.Fatal(e)
			}
			return
		}
		rowsBefore, eventsBefore := sum()
		for i := 0; i < 600; i++ {
			if code := floodRequest(fh, "198.51.100."+strconv.Itoa(i%200)+":"+strconv.Itoa(2000+i), ""); code != 401 {
				t.Fatalf("anonymous: %d", code)
			}
		}
		if rows, _ := sum(); rows-rowsBefore > 100 {
			t.Fatalf("flood grew audit by %d rows", rows-rowsBefore)
		}
		if w := request(fh, "GET", adminPrefix+"dashboard"+fixtureQuery, adminToken(t, c)); w.Code != 200 {
			t.Fatalf("admin read failed after flood: %d", w.Code)
		}
		clock = fixtureNow.Add(2 * denySummaryWindow)
		floodRequest(fh, "203.0.113.200:1", "")
		if _, events := sum(); events-eventsBefore != 601 {
			t.Fatalf("flood not fully evidenced by rows plus summaries: %d", events-eventsBefore)
		}
	})
	t.Run("denials_and_audit_failure", func(t *testing.T) {
		deniedBefore, e := requestCount(admin, `SELECT count(*) FROM platform_admin_audit WHERE subject_id=$1 AND outcome='denied'`, merchantSubject)
		if e != nil {
			t.Fatal(e)
		}
		for _, role := range []string{"owner", "admin", "content", "operator", "moderator", "viewer", "member"} {
			if w := request(h, "GET", adminPrefix+"dashboard", merchantToken(t, c, role)); w.Code != 403 {
				t.Fatal("merchant access allowed")
			}
		}
		denied, e := requestCount(admin, `SELECT count(*) FROM platform_admin_audit WHERE subject_id=$1 AND outcome='denied'`, merchantSubject)
		if e != nil || denied-deniedBefore != 7 {
			t.Fatal("verified merchant denials not audited")
		}
		forged := request(h, "GET", adminPrefix+"dashboard", "unsigned.identity.token")
		if forged.Code != 401 {
			t.Fatal("forged token accepted")
		}
		anonymous, e := requestCount(admin, `SELECT count(*) FROM platform_admin_audit WHERE subject_id IS NULL AND outcome='denied'`)
		if e != nil || anonymous < 1 {
			t.Fatal("anonymous denial not audited")
		}
		// Revoke INSERT from the specific NOLOGIN audit role: reads fail closed.
		var auditRole string
		_ = admin.QueryRow(ctx, `SELECT 'platform_admin_audit_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&auditRole)
		execSQL(t, admin, `REVOKE INSERT ON platform_admin_audit FROM `+auditRole)
		if w := request(h, "GET", adminPrefix+"dashboard", adminToken(t, c)); w.Code != 503 {
			t.Fatal("read succeeded without durable audit")
		}
		execSQL(t, admin, `GRANT INSERT ON platform_admin_audit TO `+auditRole)
	})
	t.Run("recorded_zero_and_negative_net_corrections", func(t *testing.T) {
		q := query{From: time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), Limit: 25}
		beforeHistory, e := repo.Dashboard(ctx, q, "dev", fixtureNow)
		if e != nil {
			t.Fatal(e)
		}
		for _, id := range []string{"terminal_ended", "terminal_failed", "control_lost", "runtime_lost", "supervisor_interventions", "live_credit_minutes_used", "live_credit_adjustments", "live_credit_minutes_refunded", "moderation_approved", "moderation_blocked", "moderation_rejected"} {
			wantBusinessUnknown(t, beforeHistory, id)
		}
		assertDashboardMetricContract(t, beforeHistory, false)
		q.From, q.To = fixtureNow, fixtureNow.Add(time.Hour)
		zero, e := repo.Dashboard(ctx, q, "dev", q.To)
		if e != nil {
			t.Fatal(e)
		}
		for _, id := range []string{"terminal_failed", "control_lost", "runtime_lost", "supervisor_interventions", "live_credit_minutes_used", "live_credit_minutes_refunded", "moderation_approved", "moderation_blocked", "moderation_rejected"} {
			wantValue(t, zero, id, 0)
		}
		assertDashboardMetricContract(t, zero, false)
		q.From = time.Date(2026, 10, 5, 3, 0, 0, 0, time.UTC)
		q.To = q.From.Add(time.Hour)
		negative, e := repo.Dashboard(ctx, q, "local", fixtureNow)
		if e != nil {
			t.Fatal(e)
		}
		wantValue(t, negative, "live_credit_minutes_used", -1)
		wantValue(t, negative, "live_credit_minutes_refunded", 1)
		assertDashboardMetricContract(t, negative, false)
	})
	t.Run("business_metrics", func(t *testing.T) { verifyBusinessPostgres(t, repo, admin) })
	t.Run("returned_credit_excludes_grants_debits_and_out_of_window_rows", func(t *testing.T) {
		for _, item := range []struct {
			kind, direction, at string
			ms                  int
		}{
			{"grant", "credit", "2026-10-07T01:00:00Z", 600000},
			{"adjustment", "debit", "2026-10-07T02:00:00Z", 120000},
			{"adjustment", "credit", "2026-10-07T03:00:00Z", 0},
			{"adjustment", "credit", "2026-10-08T00:00:00Z", 180000},
		} {
			execSQL(t, admin, `INSERT INTO live_credit_ledger_entries
                (tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,reason_code,idempotency_key,actor_id,created_at)
                VALUES ('10000000-0000-4000-8000-000000000002',
                CASE WHEN $1='grant' THEN NULL ELSE '40000000-0000-4000-8000-000000000002' END,
                CASE WHEN $1='grant' THEN NULL ELSE 'runtime-2' END,
                CASE WHEN $1='grant' THEN NULL ELSE 'current' END,
                $1,$2,$3,'late_evidence_correction',$4,'fixture',$5)`,
				item.kind, item.direction, item.ms, "phase2-"+item.at, item.at)
		}
		q := query{From: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), Limit: 25}
		out, err := repo.Dashboard(ctx, q, "local", q.To)
		if err != nil {
			t.Fatal(err)
		}
		assertDashboardMetricContract(t, out, false)
		wantValue(t, out, "live_credit_minutes_refunded", 0)
		wantValue(t, out, "credit_granted_minutes", 10)
		wantValue(t, out, "credit_adjusted_minutes", -2)
		wantValue(t, out, "live_credit_adjustments", 2) // Includes the zero-amount audit.
		q.From, q.To = q.To, q.To.Add(24*time.Hour)
		out, err = repo.Dashboard(ctx, q, "local", q.To)
		if err != nil {
			t.Fatal(err)
		}
		assertDashboardMetricContract(t, out, false)
		wantValue(t, out, "live_credit_minutes_refunded", 3)
	})
	t.Run("failure_initializes_terminal_family_before_end_evidence", func(t *testing.T) {
		// Append an earlier failure; terminal records are immutable. All ended
		// evidence is later than To, so only this failure initializes history.
		execSQL(t, admin, `INSERT INTO ai_runtime_terminal_outcomes
            (tenant_id,stream_session_id,generation,runtime_session_id,terminal_record_id,record_hash,terminal_phase,reason_code,failure_class,business_outcome,source,terminal_sequence,first_ai_broadcast,terminal_at,recorded_at)
            VALUES ('10000000-0000-4000-8000-000000000002','40000000-0000-4000-8000-000000000002','history-failure','runtime-history','tr:'||repeat('e',64),repeat('e',64),'failed','execution_failed','control_lost','FAILED','api_supervisor',1,true,'2026-07-03T01:45:00Z','2026-07-03T01:45:00Z')`)
		q := query{From: time.Date(2026, 7, 3, 1, 46, 0, 0, time.UTC), To: time.Date(2026, 7, 3, 2, 0, 0, 0, time.UTC), Limit: 25}
		out, err := repo.Dashboard(ctx, q, "local", fixtureNow)
		if err != nil {
			t.Fatal(err)
		}
		assertDashboardMetricContract(t, out, false)
		for _, id := range []string{"terminal_ended", "terminal_failed", "control_lost", "runtime_lost", "supervisor_interventions"} {
			wantValue(t, out, id, 0)
		}
	})
	t.Run("mvp_m2_live_metrics", func(t *testing.T) { verifyMVPM2LivePostgres(t, repo, admin) })
}
func requestCount(p *pgxpool.Pool, sql string, args ...any) (int, error) {
	var n int
	e := p.QueryRow(context.Background(), sql, args...).Scan(&n)
	return n, e
}
