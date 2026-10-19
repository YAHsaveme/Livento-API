package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// A top-up pack delivers credit and NOTHING else: settling it must not create or move the tenant's subscription, and
// buying one while on a plan leaves that plan and its period exactly as they were.
func TestTopupSettlementGrantsCreditButNeverTouchesTheSubscription(t *testing.T) {
	e := newSettleEnv(t)
	topup := uuid.NewString()
	e.exec(`INSERT INTO service_plans (id, code, name, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count,
	                                   is_active, checkout_enabled, live_credit_minutes, product_kind)
	        VALUES ($1, $2, 'Nạp thử', 540000, 540000, 0, 'day', 1, TRUE, TRUE, 30, 'topup')`, topup, "topup-"+topup[:8])

	// 1. no subscription yet: a top-up must not invent one
	o := e.order(topup, "payos", "500000"+uuid.NewString()[:6], 540_000, 30, time.Now())
	r := e.apply(cb(o, "topup-1", 0))
	if !r.Settled || r.Order.CreditGrantStatus != domain.CreditGrantPending || r.Order.CreditGrantMS != 1_800_000 {
		t.Fatalf("the credit is queued for the grant worker: %+v", r.Order)
	}
	if r.Order.ProductKind != "topup" || r.Order.PlanName != "Nạp thử" {
		t.Fatalf("the settled order reports the product it was: %+v", r.Order)
	}
	if _, _, found := e.subscription(); found {
		t.Fatal("a top-up must never create a subscription")
	}

	// 2. a tenant on a plan keeps that plan and its end date
	plan := e.plan("monthly", 999_000, intp(60))
	po := e.order(plan, "payos", "510000"+uuid.NewString()[:6], 999_000, 60, time.Now().Add(-time.Minute))
	e.apply(cb(po, "plan-1", 0))
	planID, _, found := e.subscription()
	if !found || planID != plan {
		t.Fatalf("the plan purchase created the subscription: %v %v", planID, found)
	}
	endBefore := e.subscriptionEnd()
	o2 := e.order(topup, "payos", "520000"+uuid.NewString()[:6], 540_000, 30, time.Now())
	e.apply(cb(o2, "topup-2", 0))
	planAfter, _, _ := e.subscription()
	if planAfter != plan || !e.subscriptionEnd().Equal(endBefore) {
		t.Fatalf("a top-up must leave the plan and its end date alone: plan %v end %v -> %v", planAfter, endBefore, e.subscriptionEnd())
	}
}

// The plan catalog never lists a top-up, and the top-up list never lists a plan.
func TestCatalogAndTopupListsAreSeparate(t *testing.T) {
	e := newSettleEnv(t)
	plans, err := e.repo.ListActivePlans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	topups, err := e.repo.ListActiveTopups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.ProductKind != "plan" {
			t.Fatalf("a top-up leaked into the plan catalog: %s", p.Code)
		}
	}
	if len(topups) < 4 {
		t.Fatalf("the four seeded top-up packs are listed, got %d", len(topups))
	}
	for _, p := range topups {
		if p.ProductKind != "topup" || p.LiveCreditMinutes == nil || *p.LiveCreditMinutes < 1 {
			t.Fatalf("a top-up delivers credit: %+v", p)
		}
	}
}

// A top-up with no credit is refused by the table itself.
func TestATopupWithoutCreditIsRefusedByTheTable(t *testing.T) {
	e := newSettleEnv(t)
	id := uuid.NewString()
	_, err := e.pool.Exec(context.Background(), `INSERT INTO service_plans (id, code, name, amount_vnd, original_amount_vnd, billing_period_months, is_active, product_kind)
	        VALUES ($1, $2, 'x', 1000, 1000, 0, FALSE, 'topup')`, id, "bad-"+id[:8])
	if err == nil {
		t.Fatal("a top-up that delivers no credit must be refused")
	}
}
