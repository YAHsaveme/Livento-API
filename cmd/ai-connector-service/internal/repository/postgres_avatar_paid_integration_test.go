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
	// No subscription row at all, and another tenant's paid row, never leak across tenants.
	if got, err := e.ownerRepo.(interface {
		TenantHasPaidPlan(context.Context, string) (bool, error)
	}).TenantHasPaidPlan(ctx, e.tenant(t)); err != nil || got {
		t.Fatalf("tenant without a subscription: %v %v", got, err)
	}
}
