package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Group 1 catalog (migrations 000100/000101) on a real PostgreSQL: LIVENTO_M3_TEST_DATABASE_URL.

// restoreCatalog puts the ten packs back to the 000110 seed (sale closed), whatever other tests did to the shared database.
func (e *settleEnv) restoreCatalog() {
	e.t.Helper()
	for _, p := range unitPlans {
		e.exec(`UPDATE service_plans SET amount_vnd = $2, original_amount_vnd = $2, live_credit_minutes = NULLIF($3, 0), photo_units = $4, video_units = $5,
			credit_validity_seconds = 30*86400, billing_period_unit = 'day', billing_period_count = 30, is_active = TRUE, checkout_enabled = FALSE WHERE code = $1`,
			p.code, p.amount, p.minutes, p.photo, p.video)
	}
	// like the migrations leave it: the minutes-only packs of the credit-pack era stay retired
	e.exec(`UPDATE service_plans SET is_active = FALSE, checkout_enabled = FALSE WHERE code IN ('day-30m','day-60m','week-420m','month-1800m')`)
}

// The catalog served to customers carries the three allowances and only the ten packs are on sale once activated.
func TestPlanCatalogOnlyTheTenUnitPacksAreServedAfterActivation(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	activate := readRepoFile(t, "scripts/activate-plan-catalog-v2.sql")
	e.restoreCatalog()
	if plans, err := e.repo.ListActivePlans(ctx); err != nil {
		t.Fatal(err)
	} else {
		for _, p := range plans {
			if strings.Contains(tenCodes, "'"+p.Code+"'") {
				t.Fatalf("%s is on sale before the activation script", p.Code)
			}
		}
	}
	e.exec(activate)
	listed := map[string]domain.ServicePlan{}
	plans, err := e.repo.ListActivePlans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		listed[p.Code] = p
	}
	for _, want := range unitPlans {
		p, ok := listed[want.code]
		if !ok || p.AmountVND != want.amount || p.PhotoUnits != want.photo || p.VideoUnits != want.video || p.LiveMinutes != want.minutes || p.ProductKind != "plan" || !p.CheckoutEnabled ||
			p.CreditValiditySeconds == nil || *p.CreditValiditySeconds != 30*86400 ||
			(want.minutes == 0) != (p.LiveCreditMinutes == nil) || (want.minutes > 0 && *p.LiveCreditMinutes != want.minutes) {
			t.Fatalf("%s: %+v", want.code, p)
		}
	}
	for _, hidden := range []string{"free", "trial"} {
		if _, ok := listed[hidden]; ok {
			t.Fatalf("%s must not be in the public catalog", hidden)
		}
	}
	trial, err := e.repo.GetActivePlanByCode(ctx, "trial")
	if err != nil || trial.CheckoutEnabled || trial.AmountVND != 0 || trial.LiveMinutes != 10 || trial.PhotoUnits != 0 || trial.VideoUnits != 0 ||
		trial.CreditValiditySeconds == nil || *trial.CreditValiditySeconds != 7*86400 {
		t.Fatalf("trial: %+v %v", trial, err)
	}
	e.restoreCatalog() // leave the shared database with the sale closed
}

func (e *settleEnv) walletOrder(planID string, ms int64, photo, video int) *domain.PaymentOrder {
	e.t.Helper()
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: planID, Provider: "payos",
		ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
		ExpiresAt: time.Now().Add(15 * time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", CreditGrantMS: ms, PhotoUnits: photo, VideoUnits: video,
	}
	_ = e.pool.QueryRow(context.Background(), `SELECT credit_validity_seconds, amount_vnd, catalog_version FROM service_plans WHERE id = $1`, planID).Scan(&o.CreditValiditySeconds, &o.AmountVND, &o.PlanCatalogVersion)
	if ms > 0 || photo > 0 || video > 0 {
		o.GrantKey, o.GrantReason = "order:"+o.ID, "plan purchase"
	}
	if err := e.repo.CreatePaymentOrder(context.Background(), o); err != nil {
		e.t.Fatal(err)
	}
	return o
}

func TestUnitsOnlyOrderSettlesToPendingGrantAndIsClaimable(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("wallet", 100_000, nil)
	e.exec(`UPDATE service_plans SET photo_units = 20, video_units = 2, credit_validity_seconds = 2592000 WHERE id = $1`, plan)
	o := e.walletOrder(plan, 0, 20, 2)
	var photo, video int
	if err := e.pool.QueryRow(ctx, `SELECT photo_units_granted, video_units_granted FROM payment_orders WHERE id = $1`, o.ID).Scan(&photo, &video); err != nil || photo != 20 || video != 2 {
		t.Fatalf("units frozen on the order: %d %d %v", photo, video, err)
	}
	res := e.apply(cb(o, "paid", 0))
	if !res.Settled || res.Order.CreditGrantStatus != domain.CreditGrantPending || res.Order.PhotoUnits != 20 || res.Order.VideoUnits != 2 {
		t.Fatalf("a units-only order must queue a grant: %+v", res.Order)
	}
	claimed, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute)
	if err != nil || claimed.PhotoUnits != 20 || claimed.VideoUnits != 2 || claimed.GrantKey != "order:"+o.ID {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil { // replay is a no-op
		t.Fatal(err)
	}
	var status string
	if err := e.pool.QueryRow(ctx, `SELECT credit_grant_status FROM payment_orders WHERE id = $1`, o.ID).Scan(&status); err != nil || status != "granted" {
		t.Fatalf("status: %s %v", status, err)
	}
	// An order that carries nothing stays 'none'; a duplicate callback does not settle again.
	plain := e.walletOrder(e.plan("plain", 100_000, nil), 0, 0, 0)
	if r := e.apply(cb(plain, "paid", 0)); r.Order.CreditGrantStatus != domain.CreditGrantNone {
		t.Fatalf("plain order: %+v", r.Order)
	}
	if r := e.apply(cb(o, "paid-again", 0)); r.Settled {
		t.Fatal("second callback must not settle again")
	}
}

func TestCheckoutRefusesWhenThePlanUnitsChangedAfterTheRead(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("wallet-changed", 100_000, nil)
	e.exec(`UPDATE service_plans SET photo_units = 10, video_units = 1 WHERE id = $1`, plan)
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: plan, Provider: "payos",
		ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
		ExpiresAt: time.Now().Add(time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", PhotoUnits: 10, VideoUnits: 0,
		GrantKey: "order:x", GrantReason: "plan purchase",
	}
	if err := e.repo.CreatePaymentOrder(context.Background(), o); !errors.Is(err, domain.ErrPlanChanged) {
		t.Fatalf("stale units must be refused: %v", err)
	}
}

// Group 3A: closing a plan (inactive or checkout off) after the checkout read must stop the order in the same statement.
func TestCheckoutRefusesAPlanClosedAfterTheRead(t *testing.T) {
	e := newSettleEnv(t)
	for name, closeSQL := range map[string]string{"deactivated": `is_active = FALSE`, "checkout closed": `checkout_enabled = FALSE`} {
		plan := e.plan("closed-"+strings.ReplaceAll(name, " ", "-"), 100_000, nil)
		build := func() *domain.PaymentOrder {
			return &domain.PaymentOrder{
				ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: plan, Provider: "payos",
				ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
				ExpiresAt: time.Now().Add(time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", GrantKey: "order:" + uuid.NewString(), GrantReason: "plan purchase",
			}
		}
		if err := e.repo.CreatePaymentOrder(context.Background(), build()); err != nil {
			t.Fatalf("%s: an open plan sells: %v", name, err)
		}
		e.exec(`UPDATE service_plans SET `+closeSQL+` WHERE id = $1`, plan)
		if err := e.repo.CreatePaymentOrder(context.Background(), build()); !errors.Is(err, domain.ErrPlanChanged) {
			t.Fatalf("%s: a closed plan must refuse the order: %v", name, err)
		}
	}
}

// Round 2: a closure that holds the plan row uncommitted must be waited for, not raced: the order sees the closed flags afterwards.
func TestCheckoutWaitsForAnUncommittedPlanClosureAndThenRefuses(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("race-close", 100_000, nil)
	ctx := context.Background()
	closure, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closure.Rollback(ctx)
	if _, err := closure.Exec(ctx, `UPDATE service_plans SET checkout_enabled = FALSE WHERE id = $1`, plan); err != nil {
		t.Fatal(err)
	}
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: plan, Provider: "payos",
		ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
		ExpiresAt: time.Now().Add(time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", GrantKey: "order:" + uuid.NewString(), GrantReason: "plan purchase",
	}
	done := make(chan error, 1)
	go func() { done <- e.repo.CreatePaymentOrder(ctx, o) }()
	select {
	case err := <-done:
		t.Fatalf("the order must wait for the uncommitted closure, it returned: %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	if err := closure.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, domain.ErrPlanChanged) {
			t.Fatalf("after the closure committed the order is refused: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the order never finished")
	}
}
