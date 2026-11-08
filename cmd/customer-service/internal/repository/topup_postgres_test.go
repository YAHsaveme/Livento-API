package repository

import (
	"context"
	"strings"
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
	for _, p := range topups {
		// Group 1 (migration 000101): the seeded top-up packs are retired and never offered.
		if strings.Contains(" topup_30 topup_60 topup_150 topup_300 day-30m day-60m week-420m month-1800m ", " "+p.Code+" ") {
			t.Fatalf("a retired top-up pack is still offered: %s", p.Code)
		}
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

// What an order does is decided by the kind frozen on it at checkout, never by the live catalog row: reclassifying a
// plan or a pack between checkout and the payment callback must not change what that order does to the subscription.
func TestOrderKindIsFrozenAtCheckoutAndSurvivesCatalogEdits(t *testing.T) {
	e := newSettleEnv(t)

	// a top-up ordered, then the catalog row is turned into a plan before the payment arrives
	topup := uuid.NewString()
	e.exec(`INSERT INTO service_plans (id, code, name, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count,
	                                   is_active, checkout_enabled, live_credit_minutes, product_kind)
	        VALUES ($1, $2, 'Nap', 540000, 540000, 0, 'day', 1, TRUE, TRUE, 30, 'topup')`, topup, "frz-"+topup[:8])
	o := e.order(topup, "payos", "600000"+uuid.NewString()[:6], 540_000, 30, time.Now())
	if o.ProductKind != "topup" {
		t.Fatalf("the order freezes the kind of the product it was created for, got %q", o.ProductKind)
	}
	e.exec(`UPDATE service_plans SET product_kind = 'plan', live_credit_minutes = NULL WHERE id = $1`, topup)
	r := e.apply(cb(o, "frz-1", 0))
	if r.Order.ProductKind != "topup" {
		t.Fatalf("settlement reads the frozen kind: %q", r.Order.ProductKind)
	}
	if _, _, found := e.subscription(); found {
		t.Fatal("a top-up order must not create a subscription even if its catalog row was reclassified meanwhile")
	}

	// and the other way round: a plan order stays a plan order after the row is edited into a top-up
	plan := e.plan("frozenplan", 999_000, intp(60))
	po := e.order(plan, "payos", "610000"+uuid.NewString()[:6], 999_000, 60, time.Now())
	e.exec(`UPDATE service_plans SET product_kind = 'topup' WHERE id = $1`, plan)
	e.apply(cb(po, "frz-2", 0))
	if planID, _, found := e.subscription(); !found || planID != plan {
		t.Fatalf("a plan order still creates its subscription: %v %v", planID, found)
	}
}
