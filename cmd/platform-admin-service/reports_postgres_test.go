package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Group 3B on a real PostgreSQL through the restricted reader role (rolled back at the end).

func g3bTx(t *testing.T) (context.Context, pgx.Tx, func(string, ...any)) {
	t.Helper()
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return ctx, tx, func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v: %s", err, sql)
		}
	}
}

func TestGroup3BRevenueByPlanNetOfRefundsAndFilters(t *testing.T) {
	ctx, tx, exec := g3bTx(t)
	user, tenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'h')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'T',$1::text,$2)`, tenant, user)
	pro, topup := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES($1,'g3b_pro','Pro',100000,100000,1)`, pro)
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months,product_kind,live_credit_minutes) VALUES($1,'g3b_topup','Top',50000,50000,0,'topup',30)`, topup)
	from := time.Date(1997, 2, 10, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	order := func(plan, kind string, amount int64, status string, paid time.Time) string {
		id := uuid.NewString()
		photo, video := 0, 0
		if kind == "plan" {
			photo, video = 20, 2
		}
		exec(`INSERT INTO payment_orders(id,tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at,product_kind,photo_units_granted,video_units_granted,grant_key,grant_reason)
			VALUES($1::uuid,$2,$3,$4,'payos',$1::text,$1::text,$5,$6,$7,$8,$9,$10,$11,$12,CASE WHEN $11::int+$12::int>0 THEN 'order:'||$1::text END,CASE WHEN $11::int+$12::int>0 THEN 'plan purchase' END)`, id, tenant, user, plan, amount, status, paid.Add(time.Hour), paid.Add(-time.Minute),
			map[bool]any{true: paid, false: nil}[status == "paid"], kind, photo, video)
		return id
	}
	o1 := order(pro, "plan", 100000, "paid", from.Add(time.Hour))
	order(pro, "plan", 100000, "paid", from.Add(2*time.Hour))
	order(pro, "plan", 100000, "pending", from.Add(3*time.Hour)) // not revenue
	o4 := order(topup, "topup", 50000, "paid", from.Add(4*time.Hour))
	order(pro, "plan", 100000, "paid", from.Add(-time.Hour)) // outside the window
	refund := func(order string, amount int64, state string, rec int64) {
		var completed, minutes any = nil, nil
		if state != "pending" {
			completed, minutes = time.Now(), rec
		}
		exec(`INSERT INTO payment_order_refunds(order_id,tenant_id,amount_vnd,reason,operator,state,minutes_granted_ms,minutes_recovered_ms,photo_units_granted,video_units_granted,photo_units_recovered,video_units_recovered,completed_at)
			VALUES($1,$2,$3,'r','op',$4,600000,$5,0,0,$6,$6,$7)`, order, tenant, amount, state, minutes, map[bool]any{true: int64(0), false: nil}[state != "pending"], completed)
	}
	refund(o1, 100000, "refunded", 250000)
	refund(o4, 50000, "pending", 0) // not counted until the clawback finished
	// unit wallet movements of the window: 12 photo consumed, 2 returned, 1 video consumed; a clawback is not usage; outside the window is ignored
	led := func(kind, entry string, amount int64, key string, at time.Time) {
		exec(`INSERT INTO unit_wallet_ledger(tenant_id,unit_kind,entry_kind,amount,idempotency_key,actor_id,reason,created_at) VALUES($1,$2,$3,$4,$5,'t','t',$6)`, tenant, kind, entry, amount, key, at)
	}
	led("photo", "consume", 12, "u1", from.Add(time.Hour))
	led("photo", "refund", 2, "u2", from.Add(2*time.Hour))
	led("video", "consume", 1, "u3", from.Add(3*time.Hour))
	led("photo", "consume", 99, "clawback:u4", from.Add(4*time.Hour))
	led("video", "consume", 50, "u5", from.Add(-time.Hour))
	led("video", "grant", 7, "u6", from.Add(time.Hour))
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	res, err := adminRevenuePlans(ctx, tx, businessQuery{From: from, To: to, Limit: 25, ObservedAt: to})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]RevenuePlanRow{}
	for _, it := range res.Items {
		by[it.PlanCode] = it
	}
	pr, tp := by["g3b_pro"], by["g3b_topup"]
	if pr.PaidCount != 2 || pr.TotalVND != 200000 || pr.RefundedCount != 1 || pr.RefundedVND != 100000 || pr.NetVND != 100000 || pr.ProductKind != "plan" {
		t.Fatalf("pro: %+v", pr)
	}
	if tp.PaidCount != 1 || tp.RefundedVND != 0 || tp.NetVND != 50000 || tp.ProductKind != "topup" {
		t.Fatalf("pending refund must not reduce revenue: %+v", tp)
	}
	if res.Totals.TotalVND != 250000 || res.Totals.NetVND != 150000 || res.Totals.PaidCount != 3 {
		t.Fatalf("totals: %+v", res.Totals)
	}
	// units sold per kind come from the paid orders (2 paid plan orders x 20 photo + 2 video; the top-up grants none), never from a price
	if pr.PhotoUnitsSold != 40 || pr.VideoUnitsSold != 4 || tp.PhotoUnitsSold != 0 || tp.VideoUnitsSold != 0 || res.Totals.PhotoUnitsSold != 40 || res.Totals.VideoUnitsSold != 4 {
		t.Fatalf("units sold: pro=%+v topup=%+v totals=%+v", pr, tp, res.Totals)
	}
	if res.UnitsUsed.Photo != 10 || res.UnitsUsed.Video != 1 {
		t.Fatalf("units used (net of refunds, without clawbacks, inside the window): %+v", res.UnitsUsed)
	}
	if only, _ := adminRevenuePlans(ctx, tx, businessQuery{From: from, To: to, Limit: 25, PlanCode: "g3b_topup"}); len(only.Items) != 1 || only.Items[0].PlanCode != "g3b_topup" {
		t.Fatalf("plan_code filter: %+v", only)
	}
	if only, _ := adminRevenuePlans(ctx, tx, businessQuery{From: from, To: to, Limit: 25, ProductKind: "plan"}); len(only.Items) != 1 || only.Items[0].ProductKind != "plan" {
		t.Fatalf("product_kind filter: %+v", only)
	}
	// The existing revenue endpoint reports the same refunds and honours the new filter.
	rev, err := adminRevenue(ctx, tx, businessQuery{From: from, To: to, Bucket: "day", Limit: 25, ObservedAt: to, ProductKind: "plan"})
	if err == nil && rev.Refunds.Value != nil {
		t.Logf("refund value %v", *rev.Refunds.Value)
	}
	if err != nil || rev.PaidCount != 2 || rev.Refunds.Availability != "available" || rev.Refunds.Value == nil || *rev.Refunds.Value != 100000 {
		t.Fatalf("revenue refunds=%v err=%v paid=%d", rev.Refunds.Value != nil && true, err, rev.PaidCount)
	}
	list, err := adminRevenueOrders(ctx, tx, businessQuery{From: from.Add(-2 * time.Hour), To: to, Limit: 25, ObservedAt: to, PlanCode: "g3b_pro", ProductKind: "plan"})
	if err != nil || list.Total != 4 {
		t.Fatalf("orders by plan: %+v %v", list, err)
	}
	refunded := 0
	for _, o := range list.Items {
		if o.OrderID == o1 && o.RefundState != nil && *o.RefundState == "refunded" && o.Status == "paid" {
			refunded++
		}
	}
	if refunded != 1 {
		t.Fatalf("the refund must show on the order: %+v", list.Items)
	}
}

func TestGroup3BRevenueTotalsIncludeGroupsBeyondDetailCap(t *testing.T) {
	ctx, tx, exec := g3bTx(t)
	// Exercise the real views by inserting the plans and orders through their source tables.
	user, tenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'h')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'T',$1::text,$2)`, tenant, user)
	from := time.Date(1996, 4, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	exec(`INSERT INTO service_plans(code,name,amount_vnd,original_amount_vnd,billing_period_months)
 SELECT 'cap_fixture_'||n,'Cap fixture',10000,10000,1 FROM generate_series(1,501) n`)
	exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at,product_kind)
 SELECT $1,$2,id,'payos',code,code,10000,'paid',$4,$3,$3,'plan'
 FROM service_plans WHERE code LIKE 'cap_fixture_%'`, tenant, user, from, to)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	got, err := adminRevenuePlans(ctx, tx, businessQuery{From: from, To: to, Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalGroups != 501 || len(got.Items) != 500 || got.Totals.PaidCount != 501 || got.Totals.NetVND != 5010000 {
		t.Fatalf("groups=%d details=%d totals=%+v", got.TotalGroups, len(got.Items), got.Totals)
	}
}

func TestGroup3BTenantCostsAndRateUsage(t *testing.T) {
	ctx, tx, exec := g3bTx(t)
	user := uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'h')`, user, user+"@invalid.test")
	from := time.Date(1998, 3, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	plan := uuid.NewString()
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES($1,'g3b_cost_plan','P',100000,100000,1)`, plan)
	type fx struct{ tenant, stream, runtime string }
	seed := func(started time.Time, ends bool, withPlan bool) fx {
		f := fx{uuid.NewString(), uuid.NewString(), ""}
		f.runtime = "rt-" + f.stream
		var ended any
		if ends {
			ended = started.Add(10 * time.Minute)
		}
		host, cfg := uuid.NewString(), uuid.NewString()
		exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'p',$1::text,$2)`, f.tenant, user)
		exec(`INSERT INTO ai_hosts(id,tenant_id,name) VALUES($1,$2,'h')`, host, f.tenant)
		exec(`INSERT INTO ai_host_configs(id,ai_host_id,tenant_id,version,status) VALUES($1,$2,$3,1,'active')`, cfg, host, f.tenant)
		exec(`INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform_account_id,status,scheduled_start_at,actual_start_at,actual_end_at)
			VALUES($1,$2,$3,$4,'T','acct','ended',$5,$5,$6)`, f.stream, f.tenant, host, cfg, started, ended)
		exec(`INSERT INTO ai_runtime_sessions(tenant_id,stream_session_id,ai_host_id,ai_host_config_id,runtime_session_id,idempotency_key,request_hash,status,metadata)
			VALUES($1,$2,$3,$4,$5,$5,repeat('a',64),'stopped','{"execution_generation":"g1"}')`, f.tenant, f.stream, host, cfg, f.runtime)
		if withPlan {
			exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at,product_kind)
				VALUES($1,$2,$3,'payos',$4,$4,100000,'paid',$5,$6,$6,'plan')`, f.tenant, user, plan, "po-"+f.tenant, from.Add(time.Hour), from.Add(-48*time.Hour))
		}
		return f
	}
	a := seed(from.Add(2*time.Hour), true, true)
	b := seed(from.Add(3*time.Hour), false, false)
	// Revenue basis of the avatar margin: paid in window counts, a completed refund is netted, unpaid and out-of-window orders are ignored.
	revOrder := func(f fx, amount int64, status string, paid time.Time) string {
		id := uuid.NewString()
		var paidAt any
		if status == "paid" {
			paidAt = paid
		}
		exec(`INSERT INTO payment_orders(id,tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at,product_kind)
			VALUES($1::uuid,$2,$3,$4,'payos',$1::text,$1::text,$5,$6,$7,$8,$9,'plan')`, id, f.tenant, user, plan, amount, status, paid.Add(time.Hour), paid.Add(-time.Minute), paidAt)
		return id
	}
	revOrder(a, 200000, "paid", from.Add(time.Hour))
	refunded := revOrder(a, 80000, "paid", from.Add(2*time.Hour))
	exec(`INSERT INTO payment_order_refunds(order_id,tenant_id,amount_vnd,reason,operator,state,minutes_granted_ms,minutes_recovered_ms,photo_units_granted,video_units_granted,photo_units_recovered,video_units_recovered,completed_at)
		VALUES($1,$2,80000,'r','op','refunded',600000,0,0,0,0,0,$3)`, refunded, a.tenant, time.Now())
	revOrder(a, 50000, "pending", from.Add(3*time.Hour))
	revOrder(a, 70000, "paid", to.Add(time.Hour))
	ev := func(f fx, kind, key, provider, model string, in, out any, seconds any) {
		exec(`INSERT INTO session_cost_events(tenant_id,stream_session_id,runtime_session_id,generation,event_id,cost_kind,cost_key,provider,model,usage_source,input_tokens,output_tokens,seconds,occurred_at,content_hash)
			VALUES($1,$2,$3,'g1',$4,$5,$6,$7,$8,'provider',$9,$10,$11,$12,repeat('e',64))`, f.tenant, f.stream, f.runtime, "uk:"+uuid.NewString(), kind, key, provider, model, in, out, seconds, from.Add(5*time.Hour))
	}
	ev(a, "LLM", "c1", "openai", "gpt-x", 400, 100, nil)
	ev(a, "LLM", "c2", "openai", "gpt-x", 600, 400, nil)
	ev(a, "AVATAR", "s:0", "lemonslice", "", nil, nil, 60.0)
	ev(b, "LLM", "c1", "openai", "gpt-x", 1000, 1000, nil)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: from, To: to, Limit: 25, ObservedAt: to}
	data, err := adminTenantCosts(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Tenants) != 2 {
		t.Fatalf("tenants: %+v", data.Tenants)
	}
	in, out, per := 1.0, 2.0, 0.19
	card := &rateCard{Version: "g3b", LLM: []llmRate{{Provider: "openai", Model: "gpt-x", InputPer1MUSD: &in, OutputPer1MUSD: &out}}, Avatar: []avatarRate{{Provider: "lemonslice", PerMinuteUSD: &per}}}
	res := computeTenantCosts(data, card, q)
	by := map[string]TenantCost{}
	for _, tc := range res.Tenants {
		by[tc.TenantID] = tc
	}
	ta, tb := by[a.tenant], by[b.tenant]
	// a: LLM 2000 in-token, 500 out-token -> 0.000002*... exact: 1000/1e6*1 + 500/1e6*2 = 0.002; avatar 60 s -> 0.19.
	if ta.PlanCode == nil || *ta.PlanCode != "g3b_cost_plan" || ta.Sessions != 1 || ta.Kinds["LLM"].Value == nil || *ta.Kinds["LLM"].Value != 0.002 ||
		ta.Kinds["AVATAR"].Value == nil || *ta.Kinds["AVATAR"].Value != 0.19 || ta.KnownUSD == nil || *ta.KnownUSD != 0.192 || ta.LiveSeconds.Availability != "available" {
		t.Fatalf("tenant a: %+v", ta)
	}
	if tb.PlanCode != nil || tb.LiveSeconds.Availability != "unknown" || tb.TotalUSD.Availability != "partial" {
		t.Fatalf("tenant b (no plan, session not ended): %+v", tb)
	}
	// a: 200000 paid + (80000 paid - 80000 refunded) in window; the 100000 order 48 h earlier, the pending and the future order do not count.
	if ta.Avatar.RevenueVND != 200000 || tb.Avatar.RevenueVND != 0 || ta.Avatar.Minutes == nil || *ta.Avatar.Minutes != 1 {
		t.Fatalf("avatar revenue/minutes: a=%+v b=%+v", ta.Avatar, tb.Avatar)
	}
	if len(res.ByPlan) != 2 || res.Summary.KnownUSD == nil {
		t.Fatalf("by plan: %+v", res.ByPlan)
	}
	// Without a rate card everything is unknown, never 0.
	if none := computeTenantCosts(data, nil, q); none.Summary.KnownUSD != nil || none.Summary.TotalUSD.Availability != "unknown" {
		t.Fatalf("no card: %+v", none.Summary)
	}
	usage, err := adminRateUsageFor(ctx, tx, q)
	if err != nil || len(usage) < 2 {
		t.Fatalf("usage %v %v", usage, err)
	}
	cov := computeRateCoverage(usage, &rateCard{Version: "x"}, q)
	if cov.Missing != len(cov.Entries) || cov.Missing < 2 {
		t.Fatalf("an empty card misses everything: %+v", cov)
	}
}

// adminRateUsageFor runs the rate-usage statement inside the test transaction.
func adminRateUsageFor(ctx context.Context, tx pgx.Tx, q businessQuery) ([]rateUsage, error) {
	rows, err := tx.Query(ctx, `SELECT cost_kind, provider, model, count(*) FROM public.platform_admin_session_costs_v1
 WHERE cost_kind IS NOT NULL AND session_started_at >= $1 AND session_started_at < $2 GROUP BY cost_kind, provider, model ORDER BY 1,2,3`, q.From, q.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rateUsage
	for rows.Next() {
		var u rateUsage
		if err := rows.Scan(&u.Kind, &u.Provider, &u.Model, &u.Events); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func TestGroup3BAuditRowsViewIsBoundedFilteredAndNewestFirst(t *testing.T) {
	repo, db := testPGRepo(t)
	ctx := context.Background()
	op, other := uuid.NewString(), uuid.NewString()
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	// The access log is append-only, so these rows stay; every filter below is scoped to a fresh operator id.
	for i, r := range []struct{ subject, route, outcome string }{{op, "dashboard", "allowed"}, {op, "dashboard", "denied"}, {op, "unknown", "allowed"}, {other, "dashboard", "allowed"}} {
		execSQL(t, db, `INSERT INTO platform_admin_audit(subject_id,route,outcome,recorded_at) VALUES($1,$2,$3,$4)`, r.subject, r.route, r.outcome, base.Add(time.Duration(i)*time.Minute))
	}
	q := auditRowsQuery{From: base.Add(-time.Minute), To: time.Now().UTC().Add(time.Minute), Operator: op, Limit: 2}
	page, err := repo.AdminAuditRows(ctx, q)
	if err != nil || len(page.Items) != 2 || !page.HasMore || page.NextOffset == nil || *page.NextOffset != 2 {
		t.Fatalf("page: %+v %v", page, err)
	}
	if page.Items[0].Route != "unknown" || !page.Items[0].RecordedAt.After(page.Items[1].RecordedAt) {
		t.Fatalf("newest first: %+v", page.Items)
	}
	q.Offset = 2
	if last, _ := repo.AdminAuditRows(ctx, q); len(last.Items) != 1 || last.HasMore {
		t.Fatalf("last page: %+v", last)
	}
	q.Offset, q.Route, q.Outcome = 0, "dashboard", "denied"
	if one, _ := repo.AdminAuditRows(ctx, q); len(one.Items) != 1 || one.Items[0].Outcome != "denied" || one.Items[0].SubjectID == nil || *one.Items[0].SubjectID != op {
		t.Fatalf("route+outcome filter: %+v", one)
	}
	q.Operator, q.Route, q.Outcome = "", "", ""
	q.From, q.To = base.Add(-time.Minute), base.Add(90*time.Second) // time range: first two rows of the fixture only (plus any foreign row)
	if win, _ := repo.AdminAuditRows(ctx, AuditRowsQueryWindow(q, op)); len(win.Items) != 2 {
		t.Fatalf("time range: %+v", win)
	}
	// The reader sees only the reviewed columns: nothing else of the audit table.
	if _, err := repo.read.Exec(ctx, `SELECT * FROM public.platform_admin_audit LIMIT 1`); err == nil {
		t.Fatal("the reader must not read the audit table")
	}
}

// AuditRowsQueryWindow scopes a time-range query to one operator so the append-only log of other tests cannot disturb it.
func AuditRowsQueryWindow(q auditRowsQuery, op string) auditRowsQuery { q.Operator = op; return q }

// Every ledger shape and every audit route that migrations 000092..000104 allow still exists after ALL migrations were applied in
// order on a clean database, and the shapes that must stay refused are refused. 000104 extends the LIVE constraints.
func TestGroup3BMigrationShapesCompose(t *testing.T) {
	// A scratch database with EVERY migration applied in order (other suites replay old migrations in the shared one).
	admin := testPool(t, "LIVENTO_028_TEST_DATABASE_URL")
	ctx := context.Background()
	name := "g3b_compose_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })
	u, _ := url.Parse(os.Getenv("LIVENTO_028_TEST_DATABASE_URL"))
	u.Path = "/" + name
	scratch, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scratch.Close(ctx) })
	files, _ := filepath.Glob("../../migrations/*.up.sql")
	sort.Strings(files)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scratch.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
	}
	tx, err := scratch.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v: %s", err, sql)
		}
	}
	user, tenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'h')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'T',$1::text,$2)`, tenant, user)
	n := 0
	ledger := func(kind, dir string, amount int64, sessions bool, actor, reason string) error {
		n++
		var bs, rs, gen any
		if sessions {
			bs, rs, gen = "b", "r", "g"
		}
		exec(`SAVEPOINT s`)
		_, err := tx.Exec(ctx, `INSERT INTO live_credit_ledger_entries(tenant_id,business_session_id,runtime_session_id,generation,entry_kind,direction,amount_ms,reason_code,actor_id,idempotency_key)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, tenant, bs, rs, gen, kind, dir, amount, reason, actor, "k"+uuid.NewString())
		if err != nil {
			exec(`ROLLBACK TO SAVEPOINT s`)
		} else {
			exec(`RELEASE SAVEPOINT s`)
		}
		return err
	}
	for name, err := range map[string]error{
		"grant":                       ledger("grant", "credit", 1000, false, "system", "order"),
		"usage":                       ledger("usage", "debit", 1000, true, "", ""),
		"session adjustment credit":   ledger("adjustment", "credit", 5, true, "", "late_evidence_correction"),
		"session adjustment zero":     ledger("adjustment", "debit", 0, true, "", "audit"),
		"sessionless admin deduction": ledger("adjustment", "debit", 1000, false, "operator", "admin_deduct"), // Group 3A, 000103
		"order clawback":              ledger("clawback", "debit", 400, false, "operator:x", "order_refund"),
		"order clawback of nothing":   ledger("clawback", "debit", 0, false, "operator:x", "order_refund"),
	} {
		if err != nil {
			t.Errorf("allowed shape %q refused: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"clawback with a session":          ledger("clawback", "debit", 1, true, "operator", "order_refund"),
		"clawback as credit":               ledger("clawback", "credit", 1, false, "operator", "order_refund"),
		"clawback without actor":           ledger("clawback", "debit", 1, false, "", "order_refund"),
		"sessionless adjustment as credit": ledger("adjustment", "credit", 1, false, "operator", "x"),
		"unknown kind":                     ledger("refund", "debit", 1, false, "operator", "x"),
	} {
		if err == nil {
			t.Errorf("shape %q must stay refused", name)
		}
	}
	routes := []string{"plans", "plan-commands", "tenant-wallets", "credit-commands", "credit-summary", "avatars", "avatar-commands", "live-sessions", "session-commands",
		"tts-endpoint", "tts-commands", "password-commands", "authoring-settings", "revenue-orders", "costs-sessions", "customer-detail", "support-command",
		"media-orders", "media-order-commands", "revenue-plans", "costs-tenants", "costs-rates", "audit-rows", "order-commands", "dashboard", "unknown",
		// OC3 finance read reports, migration 000122.
		"finance-cash", "finance-cash-export", "finance-movements", "finance-movements-export", "finance-review-items", "finance-claims",
		"finance-receipts", "finance-tenant-classes", "finance-abandonment"}
	// The media-order routes come with Group 2 migration 000107: exempt only while that migration is not part of the chain.
	media, _ := filepath.Glob("../../migrations/000107_*.up.sql")
	mediaMigration := len(media) > 0
	for _, route := range routes {
		exec(`SAVEPOINT r`)
		_, err := tx.Exec(ctx, `INSERT INTO platform_admin_audit(route,outcome) VALUES($1,'allowed')`, route)
		if err != nil {
			exec(`ROLLBACK TO SAVEPOINT r`)
			// media-order routes belong to a later group; they are only required once its migration is part of the chain.
			if strings.HasPrefix(route, "media-order") && !mediaMigration {
				continue
			}
			t.Errorf("audit route %q refused: %v", route, err)
			continue
		}
		exec(`RELEASE SAVEPOINT r`)
	}
	// Windows: revenue-plans may span 366 days like revenue, costs routes only 31, and a bad route stays refused.
	window := func(route string, days int) error {
		exec(`SAVEPOINT w`)
		_, err := tx.Exec(ctx, `INSERT INTO platform_admin_audit(route,outcome,window_from,window_to,page_limit,page_offset) VALUES($1,'allowed',now()-make_interval(days=>$2),now(),25,0)`, route, days)
		if err != nil {
			exec(`ROLLBACK TO SAVEPOINT w`)
		} else {
			exec(`RELEASE SAVEPOINT w`)
		}
		return err
	}
	if window("revenue-plans", 366) != nil || window("revenue-plans", 367) == nil || window("costs-tenants", 31) != nil || window("costs-tenants", 32) == nil ||
		window("costs-rates", 31) != nil || window("revenue-orders", 366) != nil {
		t.Fatal("audit window limits changed")
	}
	// Finance (000122): the windowed routes span 366 days like revenue; the list routes log no window at all.
	for _, route := range []string{"finance-cash", "finance-cash-export", "finance-movements", "finance-movements-export", "finance-receipts", "finance-abandonment"} {
		if window(route, 366) != nil || window(route, 367) == nil {
			t.Fatalf("finance audit window for %s must allow 366 days and refuse 367", route)
		}
	}
	if window("finance-review-items", 31) != nil || window("finance-review-items", 32) == nil {
		t.Fatal("windowless finance list routes keep the default 31-day bound if a window is ever logged")
	}
	exec(`SAVEPOINT bad`)
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_audit(route,outcome) VALUES('not-a-route','allowed')`); err == nil {
		t.Fatal("unknown routes must stay refused")
	}
	exec(`ROLLBACK TO SAVEPOINT bad`)
}
