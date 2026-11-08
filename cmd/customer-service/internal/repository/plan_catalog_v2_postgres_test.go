package repository

import (
	"context"
	"errors"
	"os"
	"strings"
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
	activate, err := os.ReadFile("../../../../scripts/activate-plan-catalog-v2.sql")
	if err != nil {
		t.Fatal(err)
	}
	ten := `('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro')`
	down, err := os.ReadFile("../../../../migrations/000101_plan_catalog_v2.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	// ROLLOUT: a fresh seeding never opens sale (an old customer-service would lose the credit). Start from a
	// rolled-back catalog so the first up really seeds; a re-run of up must not open it either.
	e.exec(string(down))
	e.exec(string(up))
	e.exec(string(up))
	var open int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE checkout_enabled AND code IN `+ten).Scan(&open); err != nil || open != 0 {
		t.Fatalf("the migration must leave the ten packs closed: %d %v", open, err)
	}
	if plans, err := e.repo.ListActivePlans(ctx); err != nil {
		t.Fatal(err)
	} else {
		for _, p := range plans {
			if strings.Contains(ten, "'"+p.Code+"'") {
				t.Fatalf("%s is on sale before the activation script", p.Code)
			}
		}
	}
	e.exec(string(activate))
	e.exec(string(activate))
	e.exec(string(up)) // a later re-run of the migration never closes the sale again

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

// The previous catalog is restored by the down migration (and re-deactivated by the next up); a referenced new plan
// stays but is closed and inactive; no new plan keeps checkout enabled after a rollback.
func TestPlanCatalogV2DownRestoresTheLegacyCatalogAndClosesSale(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	read := func(name string) string {
		b, err := os.ReadFile("../../../../" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	up, down, activate := read("migrations/000101_plan_catalog_v2.up.sql"), read("migrations/000101_plan_catalog_v2.down.sql"), read("scripts/activate-plan-catalog-v2.sql")
	e.exec(up)
	var recorded int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM plan_catalog_v2_backup WHERE was_active AND was_checkout_enabled`).Scan(&recorded); err != nil || recorded == 0 {
		t.Fatalf("up must record the legacy plans it switches off: %d %v", recorded, err)
	}
	e.exec(activate)
	var imgID string
	if err := e.pool.QueryRow(ctx, `SELECT id::text FROM service_plans WHERE code = 'img10'`).Scan(&imgID); err != nil {
		t.Fatal(err)
	}
	e.walletOrder(imgID, 0, 50) // img10 is now referenced by an order
	e.exec(down)
	var legacyOn, newOpen, newKept, imgActive int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE code IN ('day','month','quarter','year') AND is_active AND checkout_enabled`).Scan(&legacyOn)
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE code IN ('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro','trial') AND checkout_enabled`).Scan(&newOpen)
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE code IN ('img10','img20','vid1','trial')`).Scan(&newKept)
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE code = 'img10' AND is_active`).Scan(&imgActive)
	if legacyOn != 4 || newOpen != 0 || newKept != 1 || imgActive != 0 {
		t.Fatalf("legacy restored=%d new open=%d new kept (only the referenced img10)=%d img10 active=%d", legacyOn, newOpen, newKept, imgActive)
	}
	// leave the database as the migration plus activation leave it
	e.exec(up)
	e.exec(activate)
	if _, err := e.repo.GetActivePlanByCode(ctx, "month"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("month is deactivated again by the next up: %v", err)
	}
}

// The activation script checks every pack against the price sheet in ONE transaction: one drifted pack enables nothing.
func TestActivationRefusesADriftedCatalogAndEnablesNothing(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	read := func(name string) string {
		b, err := os.ReadFile("../../../../" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	up, down, activate := read("migrations/000101_plan_catalog_v2.up.sql"), read("migrations/000101_plan_catalog_v2.down.sql"), read("scripts/activate-plan-catalog-v2.sql")
	count := func() (n int) {
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM service_plans WHERE checkout_enabled AND code IN ('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro')`).Scan(&n)
		return n
	}
	for name, drift := range map[string]string{
		"amount":  `UPDATE service_plans SET amount_vnd = 1000, original_amount_vnd = 1000 WHERE code = 'combo-pro'`,
		"credit":  `UPDATE service_plans SET credit_granted = 1 WHERE code = 'combo-pro'`,
		"minutes": `UPDATE service_plans SET live_credit_minutes = 1 WHERE code = 'live55'`,
		"expiry":  `UPDATE service_plans SET credit_validity_seconds = 86400 WHERE code = 'img10'`,
		"period":  `UPDATE service_plans SET billing_period_count = 7 WHERE code = 'vid1'`,
		"kind":    `UPDATE service_plans SET is_active = FALSE WHERE code = 'img20'`,
	} {
		e.exec(down)
		e.exec(up)
		e.exec(drift)
		if _, err := e.pool.Exec(ctx, activate); err == nil || !strings.Contains(err.Error(), "drifted") {
			t.Fatalf("%s: a drifted pack must abort the activation, got %v", name, err)
		}
		if n := count(); n != 0 {
			t.Fatalf("%s: a failed activation must enable nothing, %d are on sale", name, n)
		}
	}
	e.exec(down)
	e.exec(up) // the up migration restores the catalog values
	e.exec(activate)
	if count() != 10 {
		t.Fatalf("a clean catalog activates all ten, got %d", count())
	}
}

// The 000100 rollback drops only the (empty) wallet tables: the credit columns and the frozen credit of any order, even
// an expired/failed/cancelled one that can still settle late, survive; wallet rows block it; down then up works again.
// Each step runs in a transaction that is rolled back, so the shared test database is left untouched.
func TestWalletDownMigrationKeepsOrderCreditAndRefusesWithWalletRows(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	read := func(name string) string {
		b, err := os.ReadFile("../../../../" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	down, up := read("migrations/000100_credit_wallet.down.sql"), read("migrations/000100_credit_wallet.up.sql")
	plan := e.plan("owed", 100_000, nil)
	e.exec(`UPDATE service_plans SET credit_granted = 110, credit_validity_seconds = 2592000 WHERE id = $1`, plan)
	var owed []string
	for _, status := range []string{"expired", "failed", "cancelled", "pending"} {
		o := e.walletOrder(plan, 0, 110)
		e.exec(`UPDATE payment_orders SET status = $2 WHERE id = $1`, o.ID, status)
		owed = append(owed, o.ID)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(sql string) error { _, err := tx.Exec(ctx, sql); return err }
	// 1. wallet rows block the rollback (the failed statement aborts the transaction, so use a savepoint)
	if err := run(`SAVEPOINT s1`); err != nil {
		t.Fatal(err)
	}
	if err := run(`INSERT INTO credit_wallet_lots (tenant_id, grant_key, granted, remaining) VALUES ('` + e.tenant + `', 'blocker', 5, 5)`); err != nil {
		t.Fatal(err)
	}
	if err := run(down); err == nil || !strings.Contains(err.Error(), "balances or ledger rows") {
		t.Fatalf("wallet rows must block the rollback: %v", err)
	}
	if err := run(`ROLLBACK TO SAVEPOINT s1`); err != nil {
		t.Fatal(err)
	}
	// 1b. fences block the 000109 rollback, and a role that cannot see every fence (no superuser, no BYPASSRLS) is refused
	fenceDown := read("migrations/000109_credit_wallet_fences.down.sql")
	if err := run(`SAVEPOINT s2`); err != nil {
		t.Fatal(err)
	}
	if err := run(`INSERT INTO credit_wallet_fences (tenant_id, consume_key) VALUES ('` + e.tenant + `', 'blocker')`); err != nil {
		t.Fatal(err)
	}
	if err := run(fenceDown); err == nil || !strings.Contains(err.Error(), "fences exist") {
		t.Fatalf("fences must block the rollback: %v", err)
	}
	if err := run(`ROLLBACK TO SAVEPOINT s2`); err != nil {
		t.Fatal(err)
	}
	if err := run(`SAVEPOINT s3`); err != nil {
		t.Fatal(err)
	}
	if err := run(`DO $r$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'fence_probe') THEN CREATE ROLE fence_probe NOSUPERUSER NOBYPASSRLS; END IF; END $r$`); err != nil {
		t.Fatal(err)
	}
	if err := run(`SET LOCAL ROLE fence_probe`); err != nil {
		t.Fatal(err)
	}
	if err := run(fenceDown); err == nil || !strings.Contains(err.Error(), "superuser or BYPASSRLS") {
		t.Fatalf("an unprivileged role must be refused: %v", err)
	}
	if err := run(`ROLLBACK TO SAVEPOINT s3`); err != nil {
		t.Fatal(err)
	}
	// 2. with an empty wallet it drops the tables only
	if err := run(`TRUNCATE credit_wallet_allocations, credit_wallet_lots, credit_wallet_ledger, credit_wallet_fences`); err != nil {
		t.Fatal(err)
	}
	// Rollbacks run newest first: 000109 (fences, dropped when empty) before 000100.
	if err := run(read("migrations/000109_credit_wallet_fences.down.sql")); err != nil {
		t.Fatal(err)
	}
	if err := run(down); err != nil {
		t.Fatalf("an empty wallet may be rolled back: %v", err)
	}
	var tables, planCredit, orderCredit, kept int
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'credit_wallet_%'`).Scan(&tables)
	_ = tx.QueryRow(ctx, `SELECT credit_granted FROM service_plans WHERE id = $1`, plan).Scan(&planCredit)
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM payment_orders WHERE id = ANY($1) AND credit_granted = 110`, owed).Scan(&orderCredit)
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conname = 'payment_orders_credit_grant_frozen_check'`).Scan(&kept)
	if tables != 0 || planCredit != 110 || orderCredit != len(owed) || kept != 1 {
		t.Fatalf("wallet tables=%d (want 0), plan credit=%d, orders keeping credit=%d/%d, relaxed check kept=%d", tables, planCredit, orderCredit, len(owed), kept)
	}
	// 3. down then up again works and the data is still there
	if err := run(up); err != nil {
		t.Fatalf("up after down: %v", err)
	}
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM payment_orders WHERE id = ANY($1) AND credit_granted = 110`, owed).Scan(&orderCredit)
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'credit_wallet_%'`).Scan(&tables)
	if orderCredit != len(owed) || tables != 3 {
		t.Fatalf("after down+up: orders keeping credit=%d, wallet tables=%d", orderCredit, tables)
	}
}

func (e *settleEnv) walletOrder(planID string, ms int64, credit int) *domain.PaymentOrder {
	e.t.Helper()
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: planID, Provider: "payos",
		ProviderOrderID: "po-" + uuid.NewString()[:8], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: 100_000,
		ExpiresAt: time.Now().Add(15 * time.Minute), PlanCatalogVersion: 1, ProductKind: "plan", CreditGrantMS: ms, CreditGranted: credit,
	}
	_ = e.pool.QueryRow(context.Background(), `SELECT credit_validity_seconds, amount_vnd, catalog_version FROM service_plans WHERE id = $1`, planID).Scan(&o.CreditValiditySeconds, &o.AmountVND, &o.PlanCatalogVersion)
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
