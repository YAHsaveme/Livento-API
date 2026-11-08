package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Group 1 catalog (migrations 000100/000101) on a real PostgreSQL: LIVENTO_M3_TEST_DATABASE_URL.

type v2Plan struct {
	code            string
	amount          int64
	minutes, credit int
	days            int64
}

var v2Plans = []v2Plan{
	{"img10", 50000, 0, 50, 30}, {"img20", 100000, 0, 110, 30}, {"img50", 250000, 0, 275, 30},
	{"vid1", 49000, 0, 49, 30}, {"vid3", 147000, 0, 172, 30}, {"vid5", 245000, 0, 294, 30},
	{"live30", 249000, 30, 50, 30}, {"live55", 419000, 55, 100, 30},
	{"combo-shop", 499000, 55, 198, 30}, {"combo-pro", 999000, 110, 421, 30},
}

func TestPlanCatalogV2OnlyNewPlansAreSold(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	up, err := os.ReadFile("../../../../migrations/000101_plan_catalog_v2.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(string(up)) // idempotent: a second run keeps the same catalog
	e.exec(string(up))

	listed := map[string]domain.ServicePlan{}
	plans, err := e.repo.ListActivePlans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		listed[p.Code] = p
	}
	for _, want := range v2Plans {
		p, ok := listed[want.code]
		if !ok || p.AmountVND != want.amount || p.CreditGranted != want.credit || p.ProductKind != "plan" || !p.CheckoutEnabled ||
			p.CreditValiditySeconds == nil || *p.CreditValiditySeconds != want.days*86400 ||
			(want.minutes == 0) != (p.LiveCreditMinutes == nil) || (want.minutes > 0 && *p.LiveCreditMinutes != want.minutes) {
			t.Fatalf("%s: %+v", want.code, p)
		}
	}
	for _, hidden := range []string{"free", "trial", "day", "month", "quarter", "year", "topup_30", "topup_60", "topup_150", "topup_300", "day-30m", "month-1800m"} {
		if _, ok := listed[hidden]; ok {
			t.Fatalf("%s must not be in the public catalog", hidden)
		}
	}
	topups, err := e.repo.ListActiveTopups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range topups {
		if p.Code == "topup_30" || p.Code == "topup_300" {
			t.Fatalf("top-up still offered: %s", p.Code)
		}
	}

	// TRIAL exists for the admin grant (10 min, 7 days) but cannot be bought; 'free' stays as the entitlement fallback.
	trial, err := e.repo.GetActivePlanByCode(ctx, "trial")
	if err != nil || trial.CheckoutEnabled || trial.AmountVND != 0 || trial.LiveCreditMinutes == nil || *trial.LiveCreditMinutes != 10 ||
		trial.CreditValiditySeconds == nil || *trial.CreditValiditySeconds != 7*86400 {
		t.Fatalf("trial: %+v %v", trial, err)
	}
	if free, err := e.repo.GetActivePlanByCode(ctx, "free"); err != nil || free.CheckoutEnabled {
		t.Fatalf("free: %+v %v", free, err)
	}
	for _, old := range []string{"day", "month", "quarter", "year", "topup_30", "topup_60", "topup_150", "topup_300"} {
		if _, err := e.repo.GetActivePlanByCode(ctx, old); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("%s must be inactive: %v", old, err)
		}
	}
}

func (e *settleEnv) walletOrder(planID string, ms int64, credit int) *domain.PaymentOrder {
	e.t.Helper()
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: planID, Provider: "payos",
		ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
		ExpiresAt: time.Now().Add(15 * time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", CreditGrantMS: ms, CreditGranted: credit,
	}
	_ = e.pool.QueryRow(context.Background(), `SELECT credit_validity_seconds FROM service_plans WHERE id = $1`, planID).Scan(&o.CreditValiditySeconds)
	if ms > 0 || credit > 0 {
		o.GrantKey, o.GrantReason = "order:"+o.ID, "plan purchase"
	}
	if err := e.repo.CreatePaymentOrder(context.Background(), o); err != nil {
		e.t.Fatal(err)
	}
	return o
}

func TestCreditOnlyOrderSettlesToPendingGrantAndIsClaimable(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("wallet", 100_000, nil)
	e.exec(`UPDATE service_plans SET credit_granted = 110, credit_validity_seconds = 2592000 WHERE id = $1`, plan)
	o := e.walletOrder(plan, 0, 110)
	var frozen int
	if err := e.pool.QueryRow(ctx, `SELECT credit_granted FROM payment_orders WHERE id = $1`, o.ID).Scan(&frozen); err != nil || frozen != 110 {
		t.Fatalf("credit frozen on the order: %d %v", frozen, err)
	}
	res := e.apply(cb(o, "paid", 0))
	if !res.Settled || res.Order.CreditGrantStatus != domain.CreditGrantPending || res.Order.CreditGranted != 110 {
		t.Fatalf("a credit-only order must queue a grant: %+v", res.Order)
	}
	claimed, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute)
	if err != nil || claimed.CreditGranted != 110 || claimed.GrantKey != "order:"+o.ID {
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
	plain := e.walletOrder(e.plan("plain", 100_000, nil), 0, 0)
	if r := e.apply(cb(plain, "paid", 0)); r.Order.CreditGrantStatus != domain.CreditGrantNone {
		t.Fatalf("plain order: %+v", r.Order)
	}
	if r := e.apply(cb(o, "paid-again", 0)); r.Settled {
		t.Fatal("second callback must not settle again")
	}
}

func TestCheckoutRefusesWhenThePlanCreditChangedAfterTheRead(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("wallet-changed", 100_000, nil)
	e.exec(`UPDATE service_plans SET credit_granted = 50 WHERE id = $1`, plan)
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: plan, Provider: "payos",
		ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
		ExpiresAt: time.Now().Add(time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", CreditGranted: 49,
		GrantKey: "order:x", GrantReason: "plan purchase",
	}
	if err := e.repo.CreatePaymentOrder(context.Background(), o); !errors.Is(err, domain.ErrPlanChanged) {
		t.Fatalf("a stale credit must be refused: %v", err)
	}
}
