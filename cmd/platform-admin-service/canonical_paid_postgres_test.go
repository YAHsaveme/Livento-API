package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCanonicalPaidEvidencePostgres(t *testing.T) {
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
	valid, invalid, tenant, plan := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(1987, 1, 1, 17, 0, 0, 0, time.UTC)
	for _, id := range []string{valid, invalid} {
		exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'fixture',$3)`, id, id+"@invalid.test", at.Add(-time.Hour))
		exec(`INSERT INTO customer_contact_profiles(user_id,survey_email_consent) VALUES ($1,'opted_in')`, id)
	}
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES ($1::uuid,'fixture',$1::text,$2)`, tenant, valid)
	// Migration 24: display price defaults to 0 and must be >= the charged amount.
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1::uuid,'canonical_'||$1::text,'fixture',2000,2000,1)`, plan)
	for _, row := range []struct {
		user    string
		created time.Time
	}{{valid, at}, {invalid, at.Add(time.Second)}} {
		id := uuid.NewString()
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,2000,'paid',$5,$6,$5)`, tenant, row.user, plan, id, at, row.created)
	}
	exec(`ALTER TABLE payment_orders FORCE ROW LEVEL SECURITY`)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	var last *time.Time
	if err := tx.QueryRow(ctx, `SELECT last_paid_at FROM platform_admin_customers_v1 WHERE user_id=$1`, invalid).Scan(&last); err != nil || last != nil {
		t.Fatalf("paid-before-created must not establish last-paid evidence: %v %v", last, err)
	}
	for _, tc := range []struct{ query, id string }{
		{`SELECT sum(paid_order_count)::bigint,sum(revenue_vnd)::bigint FROM platform_admin_revenue_by_plan_v1 WHERE plan_id=$1`, plan},
		{`SELECT sum(paid_order_count)::bigint,sum(revenue_vnd)::bigint FROM platform_admin_revenue_by_merchant_v1 WHERE merchant_id=$1`, tenant},
	} {
		var count, amount int64
		if err := tx.QueryRow(ctx, tc.query, tc.id).Scan(&count, &amount); err != nil || count != 1 || amount != 2000 {
			t.Fatalf("paid projections must accept equality and reject reversed chronology: count=%d amount=%d err=%v", count, amount, err)
		}
	}
	page, err := readSurveyCandidates(ctx, tx, surveyQuery{From: at.Add(-time.Hour), To: at.Add(time.Hour), Channel: "email", Cohort: "paying_customer", Limit: 100})
	if err != nil || len(page.Items) != 1 || page.Items[0].UserID != valid {
		t.Fatalf("survey cohort disagrees with revenue evidence: %+v %v", page, err)
	}
}
