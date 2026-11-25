package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Real restricted-role queries, rollback-only fixtures. These tests deliberately
// SKIP without the repository-owned isolated PostgreSQL harness; no mock SQL proof.
func TestBusinessPostgresWave(t *testing.T) {
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	plan, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{plan, other} {
		exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1::uuid,'bw_'||$1::text,'Wave fixture',2000,2000,1)`, id)
	}
	from := time.Date(2004, 1, 1, 17, 0, 0, 0, time.UTC) // Jan 2 midnight HCM.
	to := from.Add(24 * time.Hour)
	user, first := uuid.NewString(), uuid.NewString()
	for _, id := range []string{user, first} {
		exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'PRIVATE_HASH',$3)`, id, id+"@invalid.test", from.Add(-90*24*time.Hour))
	}
	tenant := uuid.NewString()
	exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1::uuid,'PRIVATE_WORKSPACE',$1::text,$2,$3)`, tenant, user, from.Add(-90*24*time.Hour))
	order := func(u, p, status string, created time.Time, paid any, amount int) {
		id := uuid.NewString()
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,$5,$6,$7,$7,$8)`, tenant, u, p, id, amount, status, created, paid)
	}
	// Repeat payer first paid in previous period on another plan; first-ever plan
	// attribution must be applied AFTER history selection, never reset by filter.
	order(user, other, "paid", from.Add(-time.Hour), from.Add(-time.Hour), 2000)
	order(user, plan, "paid", from.Add(-2*24*time.Hour), from, 4000) // Paid-time lower boundary.
	order(first, plan, "paid", from.Add(2*time.Hour), from.Add(3*time.Hour), 2000)
	order(first, plan, "pending", from.Add(4*time.Hour), nil, 2000)
	order(first, plan, "paid", from.Add(5*time.Hour), to, 2000)                    // Paid-time upper boundary.
	order(first, plan, "paid", from.Add(6*time.Hour), from.Add(4*time.Hour), 2000) // Invalid order.
	exec(`ALTER TABLE payment_orders FORCE ROW LEVEL SECURITY`)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: from, To: to, Bucket: "day", Limit: 25, Plan: "bw_" + plan}
	out, err := adminRevenue(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if out.PaidCount != 2 || *out.PaidRevenue.Value != 6000 || *out.AOV.Value != 3000 || out.Transactions != 4 || *out.PaymentSuccessRate.Numerator != 1 || *out.PaymentSuccessRate.Denominator != 4 || *out.PaymentSuccessRate.Value != 25 || *out.FirstTimePayers.Value != 1 {
		t.Fatalf("cohort/timestamp semantics: %+v", out)
	}
	ordersQuery := businessQuery{From: from, To: to, Limit: 1, PlanCode: "bw_" + plan, TimeBasis: "paid_at"}
	page1, err := adminRevenueOrders(ctx, tx, ordersQuery)
	if err != nil || page1.Total != out.PaidCount || len(page1.Items) != 1 || page1.Items[0].AmountVND != 2000 {
		t.Fatalf("paid cohort first page: %+v %v", page1, err)
	}
	ordersQuery.Offset = 1
	page2, err := adminRevenueOrders(ctx, tx, ordersQuery)
	if err != nil || page2.Total != page1.Total || len(page2.Items) != 1 || page2.Items[0].AmountVND != 4000 || page1.Items[0].OrderID == page2.Items[0].OrderID || page1.Items[0].AmountVND+page2.Items[0].AmountVND != *out.PaidRevenue.Value {
		t.Fatalf("paid cohort reconciliation/page two: %+v %v", page2, err)
	}
	ordersQuery.OrderStatus, ordersQuery.Offset = "pending", 0
	pending, err := adminRevenueOrders(ctx, tx, ordersQuery)
	if err != nil || pending.Total != 0 || len(pending.Items) != 0 {
		t.Fatalf("pending status must intersect with the canonical paid cohort: %+v %v", pending, err)
	}
	ordersQuery.OrderStatus = ""
	ordersQuery.TimeBasis, ordersQuery.Offset = "", 0
	created, err := adminRevenueOrders(ctx, tx, ordersQuery)
	if err != nil || created.Total != 4 {
		t.Fatalf("default created cohort: %+v %v", created, err)
	}
	if *out.PreviousPeriod.PaidRevenue.Value != 0 || out.PreviousPeriod.DeltaPercent.Value != nil {
		t.Fatalf("zero previous denominator: %+v", out.PreviousPeriod)
	}
	if len(out.Series) != 1 || !out.Series[0].At.Equal(from) || out.TimeZone != businessTimeZone {
		t.Fatalf("HCM bucket: %+v", out)
	}
	q.Plan = ""
	out, err = adminRevenue(ctx, tx, q)
	if err != nil || *out.PreviousPeriod.PaidRevenue.Value != 2000 || *out.PreviousPeriod.DeltaPercent.Value != 200 {
		t.Fatalf("previous period: %+v %v", out, err)
	}
	for bucket, expected := range map[string]time.Time{
		"week":  time.Date(2003, 12, 28, 17, 0, 0, 0, time.UTC),
		"month": time.Date(2003, 12, 31, 17, 0, 0, 0, time.UTC),
		"year":  time.Date(2003, 12, 31, 17, 0, 0, 0, time.UTC),
	} {
		q.Bucket = bucket
		bucketed, err := adminRevenue(ctx, tx, q)
		if err != nil || len(bucketed.Series) != 1 || !bucketed.Series[0].At.Equal(expected) || bucketed.Series[0].PaidCount != 2 || bucketed.Series[0].RevenueVND != 6000 {
			t.Fatalf("%s HCM boundary: %+v %v", bucket, bucketed, err)
		}
	}
	raw, err := json.Marshal(out)
	if err != nil || strings.Contains(string(raw), "PRIVATE_") {
		t.Fatalf("privacy: %s %v", raw, err)
	}
}

func TestBusinessPostgresFirstPayerTiesAcrossShops(t *testing.T) {
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, one, two, earlierPlan, laterPlan := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(1997, 1, 1, 17, 0, 0, 0, time.UTC)
	exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'PRIVATE_HASH',$3)`, user, user+"@invalid.test", at.Add(-24*time.Hour))
	for _, tenant := range []string{one, two} {
		exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1::uuid,'PRIVATE_SHOP',$1::text,$2,$3)`, tenant, user, at.Add(-24*time.Hour))
	}
	for _, plan := range []string{earlierPlan, laterPlan} {
		exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1::uuid,'tie_'||$1::text,'Tie',2000,2000,1)`, plan)
	}
	for i, tenant := range []string{one, two} {
		plan := earlierPlan
		if i == 1 {
			plan = laterPlan
		}
		id := "72000000-0000-4000-8000-000000000001"
		if i == 1 {
			id = "72000000-0000-4000-8000-000000000002"
		}
		exec(`INSERT INTO payment_orders(id,tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,$4,'momo',$5,$5,2000,'paid',$6,$6,$6)`, id, tenant, user, plan, id, at)
	}
	exec(`ALTER TABLE payment_orders FORCE ROW LEVEL SECURITY`)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: at, To: at.Add(24 * time.Hour), Bucket: "day", Limit: 100, Plan: "tie_" + laterPlan}
	out, err := adminRevenue(ctx, tx, q)
	if err != nil || out.FirstTimePayers.Value == nil || *out.FirstTimePayers.Value != 0 || out.PaidCount != 1 {
		t.Fatalf("plan filter reset equal-time first order: %+v %v", out, err)
	}
	q.Plan = ""
	out, err = adminRevenue(ctx, tx, q)
	if err != nil || out.FirstTimePayers.Value == nil || *out.FirstTimePayers.Value != 1 || out.PaidCount != 2 || out.Transactions != 2 {
		t.Fatalf("one user across shops counted twice: %+v %v", out, err)
	}
}

func TestSignupPaymentPostgresOrderingAndFollowup(t *testing.T) {
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	from := time.Date(2003, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(60 * 24 * time.Hour)
	plan, tenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1::uuid,'fp_'||$1::text,'Funnel fixture',2000,2000,1)`, plan)
	users := []string{}
	for i := 0; i < 7; i++ {
		id := uuid.NewString()
		users = append(users, id)
		signup := from
		if i == 5 {
			signup = to.Add(-30 * 24 * time.Hour)
		} // Exact maturity.
		if i == 6 {
			signup = to.Add(-30 * 24 * time.Hour).Add(time.Microsecond)
		}
		exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'PRIVATE_HASH',$3)`, id, id+"@invalid.test", signup)
	}
	exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1::uuid,'PRIVATE_WORKSPACE',$1::text,$2,$3)`, tenant, users[0], from)
	paid := func(u string, created, at time.Time) {
		id := uuid.NewString()
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,2000,'paid',$5,$5,$6)`, tenant, u, plan, id, created, at)
	}
	paid(users[0], from, from.Add(time.Hour))
	paid(users[0], from, from.Add(2*time.Hour))     // Dedupe payer.
	paid(users[1], from, from.Add(30*24*time.Hour)) // Exclusive conversion end.
	paid(users[2], from.Add(-2*time.Hour), from.Add(-time.Hour))
	paid(users[2], from, from.Add(time.Hour))                                                // First ever before signup, exclude.
	paid(users[3], from.Add(2*time.Hour), from.Add(time.Hour))                               // Paid before order, exclude.
	paid(users[5], to.Add(-30*24*time.Hour), to.Add(-30*24*time.Hour))                       // Same timestamp accepted.
	paid(users[6], to.Add(-30*24*time.Hour).Add(time.Microsecond), to.Add(-29*24*time.Hour)) // Immature converter excluded.
	exec(`ALTER TABLE payment_orders FORCE ROW LEVEL SECURITY`)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: from, To: to, Bucket: "day", Limit: 25}
	out, err := readSignupPayment(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if out.Availability != "available" || *out.OverallConversion.Numerator != 2 || *out.OverallConversion.Denominator != 6 || *out.MaturingSignups.Value != 1 || *out.P50Seconds.Value != 1800 || *out.DropOffCount.Value != 4 {
		t.Fatalf("ordered mature cohort: %+v", out)
	}
	var eligible, converted, maturing int64
	for _, point := range out.Series {
		eligible += point.EligibleSignups
		converted += point.Converted
		maturing += point.MaturingSignups
	}
	if eligible != 6 || converted != 2 || maturing != 1 {
		t.Fatalf("trend identity lost: %+v", out.Series)
	}
	rows, err := tx.Query(ctx, signupPaymentSQL, q.From, q.To, q.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var at *time.Time
		var e, c, m int64
		var median *float64
		if err := rows.Scan(&at, &e, &c, &m, &median); err != nil {
			t.Fatal(err)
		}
		if at != nil && median != nil {
			rows.Close()
			t.Fatal("bucket query computes unused percentile")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	q.Plan = "fp_" + plan
	out, err = readSignupPayment(ctx, tx, q)
	if err != nil || out.Availability != "unsupported" || out.OverallConversion.Value != nil || len(out.Steps) != 0 {
		t.Fatalf("unsupported segmentation: %+v %v", out, err)
	}
}
