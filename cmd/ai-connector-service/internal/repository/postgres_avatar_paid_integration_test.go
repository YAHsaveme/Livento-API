package repository

import (
	"context"
	"testing"
)

// TenantHasPaidPlan on the real schema: only an active, unexpired subscription to a priced non-top-up plan counts.
func TestBYOKPostgresPaidPlanDefinition(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	planID := func(where string) string {
		var id string
		if err := e.admin.QueryRow(ctx, `SELECT id::text FROM service_plans WHERE `+where+` ORDER BY code LIMIT 1`).Scan(&id); err != nil {
			t.Fatalf("seeded plan (%s): %v", where, err)
		}
		return id
	}
	free := planID(`product_kind = 'plan' AND amount_vnd = 0`)
	paid := planID(`product_kind = 'plan' AND amount_vnd > 0`)
	topup := planID(`product_kind = 'topup' AND amount_vnd > 0`)
	cases := []struct {
		name, plan, status, end string
		want                    bool
	}{
		{"paid active open-ended", paid, "active", "NULL", true},
		{"paid active in future", paid, "active", "CURRENT_TIMESTAMP + interval '10 days'", true},
		{"paid but period ended", paid, "active", "CURRENT_TIMESTAMP - interval '1 day'", false},
		{"paid but past_due", paid, "past_due", "NULL", false},
		{"paid but cancelled", paid, "cancelled", "NULL", false},
		{"paid but expired", paid, "expired", "NULL", false},
		{"free plan", free, "active", "NULL", false},
		{"top-up product", topup, "active", "NULL", false},
	}
	for _, c := range cases {
		tenant := e.tenant(t)
		e.exec(t, `INSERT INTO customer_subscriptions (tenant_id, plan_id, status, provider, current_period_start, current_period_end)
			VALUES ($1, $2, $3, 'test', CURRENT_TIMESTAMP - interval '30 days', `+c.end+`)`, tenant, c.plan, c.status)
		got, err := e.ownerRepo.(interface {
			TenantHasPaidPlan(context.Context, string) (bool, error)
		}).TenantHasPaidPlan(ctx, tenant)
		if err != nil || got != c.want {
			t.Fatalf("%s: got %v err %v, want %v", c.name, got, err, c.want)
		}
	}
	// A priced credit pack counts only while it is paid and its credit lot (same grant_key) still has minutes and has not expired.
	packOrder := func(t *testing.T, status string, amount int, grantKey string) (tenant string) {
		tenant = e.tenant(t)
		var userID string
		if err := e.admin.QueryRow(ctx, `SELECT created_by::text FROM tenants WHERE id = $1`, tenant).Scan(&userID); err != nil {
			t.Fatalf("tenant member: %v", err)
		}
		e.exec(t, `INSERT INTO payment_orders (tenant_id, user_id, plan_id, provider, provider_order_id, idempotency_key, amount_vnd, status,
				expires_at, paid_at, product_kind, credit_grant_ms, grant_key, grant_reason)
			VALUES ($1, $2, $3, 'payos', $4, $4, $5, $6, CURRENT_TIMESTAMP + interval '1 day', CURRENT_TIMESTAMP, 'topup', 1800000, $4, 'test pack')`,
			tenant, userID, topup, grantKey, amount, status)
		return tenant
	}
	lot := func(t *testing.T, tenant, grantKey, remaining, expires string) {
		e.exec(t, `INSERT INTO live_credit_lots (tenant_id, grant_key, granted_ms, remaining_ms, available_at, expires_at)
			VALUES ($1, $2, 1800000, `+remaining+`, CURRENT_TIMESTAMP - interval '1 hour', `+expires+`)`, tenant, grantKey)
	}
	packCases := []struct {
		name, status, remaining, expires string
		amount                           int
		withLot                          bool
		want                             bool
	}{
		{"paid pack, minutes left, not expired", "paid", "1000", "CURRENT_TIMESTAMP + interval '1 day'", 49000, true, true},
		{"paid pack, no expiry, minutes left", "paid", "1000", "NULL", 49000, true, true},
		{"paid pack but lot expired", "paid", "1000", "CURRENT_TIMESTAMP - interval '1 minute'", 49000, true, false},
		{"paid pack but minutes used up", "paid", "0", "CURRENT_TIMESTAMP + interval '1 day'", 49000, true, false},
		{"pack order not paid", "pending", "1000", "CURRENT_TIMESTAMP + interval '1 day'", 49000, true, false},
		{"free pack (amount 0)", "paid", "1000", "CURRENT_TIMESTAMP + interval '1 day'", 0, true, false},
		{"paid pack but no lot", "paid", "", "", 49000, false, false},
	}
	for i, c := range packCases {
		key := "pack-test-" + string(rune('a'+i))
		tenant := packOrder(t, c.status, c.amount, key)
		if c.withLot {
			lot(t, tenant, key, c.remaining, c.expires)
		}
		// Both the owner and the unprivileged app role (RLS applies, grants must allow the two extra tables).
		for _, repo := range []any{e.ownerRepo, e.appRepo} {
			got, err := repo.(interface {
				TenantHasPaidPlan(context.Context, string) (bool, error)
			}).TenantHasPaidPlan(ctx, tenant)
			if err != nil || got != c.want {
				t.Fatalf("%s: got %v err %v, want %v", c.name, got, err, c.want)
			}
		}
	}
	// Credit granted by an admin (a lot with no paid order) never makes a tenant paid.
	adminGrant := e.tenant(t)
	lot(t, adminGrant, "admin-grant-test", "1000", "CURRENT_TIMESTAMP + interval '1 day'")
	if got, err := e.ownerRepo.(interface {
		TenantHasPaidPlan(context.Context, string) (bool, error)
	}).TenantHasPaidPlan(ctx, adminGrant); err != nil || got {
		t.Fatalf("admin-granted credit: %v %v", got, err)
	}
	// No subscription row at all, and another tenant's paid row, never leak across tenants.
	if got, err := e.ownerRepo.(interface {
		TenantHasPaidPlan(context.Context, string) (bool, error)
	}).TenantHasPaidPlan(ctx, e.tenant(t)); err != nil || got {
		t.Fatalf("tenant without a subscription: %v %v", got, err)
	}
}
