package repository

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Real-Postgres suite for the order-level settlement. Set LIVENTO_M3_TEST_DATABASE_URL to a
// database migrated with the full chain. NOTE: this repository does not set app.current_tenant
// (production connects with a role that bypasses the payment RLS policies), so the suite uses an
// owner role as well; tenant isolation by RLS is NOT exercised here.

type countingNotifier struct {
	settled atomic.Int64
	granted atomic.Int64
	err     error
}

func (n *countingNotifier) PaymentSettled(context.Context, pgx.Tx, domain.PaymentOrder) error {
	n.settled.Add(1)
	return n.err
}
func (n *countingNotifier) CreditGranted(context.Context, pgx.Tx, domain.PaymentOrder) error {
	n.granted.Add(1)
	return n.err
}

type settleEnv struct {
	t        *testing.T
	pool     *pgxpool.Pool
	repo     *PostgresRepository
	notifier *countingNotifier
	tenant   string
	user     string
}

func newSettleEnv(t *testing.T) *settleEnv {
	t.Helper()
	url := os.Getenv("LIVENTO_M3_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set LIVENTO_M3_TEST_DATABASE_URL for the M3 settlement Postgres suite")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	notifier := &countingNotifier{}
	e := &settleEnv{t: t, pool: pool, repo: NewPostgresRepository(pool).WithNotifier(notifier), notifier: notifier,
		tenant: uuid.NewString(), user: uuid.NewString()}
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, e.user, e.user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, e.user)
	return e
}

func (e *settleEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *settleEnv) plan(code string, amount int64, creditMinutes *int) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO service_plans (id, code, name, amount_vnd, original_amount_vnd, billing_period_months, is_active, checkout_enabled, live_credit_minutes)
	        VALUES ($1, $2, $2, $3, $3, 1, TRUE, TRUE, $4)`, id, code+"-"+id[:8], amount, creditMinutes)
	return id
}

func intp(v int) *int { return &v }

// order creates a pending order the way CreateCheckout does (credit frozen from `minutes`).
func (e *settleEnv) order(planID, provider, providerOrderID string, amount int64, minutes int, created time.Time) *domain.PaymentOrder {
	e.t.Helper()
	o := &domain.PaymentOrder{
		ID: uuid.NewString(), TenantID: e.tenant, UserID: e.user, PlanID: planID, Provider: provider,
		ProviderOrderID: providerOrderID, IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: amount,
		ExpiresAt: time.Now().Add(15 * time.Minute), PlanCatalogVersion: 1,
	}
	// freeze the kind from the plan row, as CreateCheckout does
	_ = e.pool.QueryRow(context.Background(), `SELECT product_kind,credit_validity_seconds FROM service_plans WHERE id = $1`, planID).Scan(&o.ProductKind, &o.CreditValiditySeconds)
	if minutes > 0 {
		o.CreditGrantMS = int64(minutes) * 60_000
		o.GrantKey = "order:" + o.ID
		o.GrantReason = "plan purchase: test"
	}
	if err := e.repo.CreatePaymentOrder(context.Background(), o); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`UPDATE payment_orders SET checkout_url = 'https://pay.example/x', created_at = $2 WHERE id = $1`, o.ID, created)
	return o
}

// runID makes event keys unique per test run: the suite shares one database and the webhook
// event table is (rightly) deduplicated by key for good.
var runID = uuid.NewString()[:8]

func cb(o *domain.PaymentOrder, event string, result int) domain.PaymentCallback {
	return domain.PaymentCallback{Provider: o.Provider, EventKey: event + "-" + runID, ProviderOrderID: o.ProviderOrderID,
		ProviderTransactionID: "txn-" + event, AmountVND: o.AmountVND, ResultCode: result, Payload: []byte(`{"e":"` + event + `"}`)}
}

func (e *settleEnv) apply(c domain.PaymentCallback) *domain.SettlementResult {
	e.t.Helper()
	r, err := e.repo.ApplyPaymentCallback(context.Background(), c)
	if err != nil {
		e.t.Fatalf("apply %s: %v", c.EventKey, err)
	}
	return r
}

func (e *settleEnv) subscription() (planID string, periodStart time.Time, found bool) {
	e.t.Helper()
	err := e.pool.QueryRow(context.Background(), `SELECT plan_id::text, current_period_start FROM customer_subscriptions WHERE tenant_id = $1`, e.tenant).Scan(&planID, &periodStart)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return planID, periodStart, true
}

func TestSettlementHappensOncePerOrderWhateverTheEventKey(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(60))
	o := e.order(plan, "payos", "100000"+uuid.NewString()[:6], 100_000, 60, time.Now())

	first := e.apply(cb(o, "e1", 0))
	if !first.Settled || first.Order.Status != domain.PaymentPaid || first.Order.CreditGrantStatus != domain.CreditGrantPending ||
		first.Order.CreditGrantMS != 3_600_000 || first.Order.SettledAt == nil {
		t.Fatalf("first success must settle and queue the frozen grant: %+v", first)
	}
	if e.notifier.settled.Load() != 1 {
		t.Fatalf("the notification intent is written exactly once, in the same transaction: %d", e.notifier.settled.Load())
	}
	_, start1, found := e.subscription()
	if !found {
		t.Fatal("the subscription is applied at settlement")
	}

	// A different event key for the same order (duplicate delivery, late success, late failure)
	// must change neither the subscription nor the credit.
	second := e.apply(cb(o, "e2-other-key", 0))
	late := e.apply(cb(o, "e3-late-failure", 1))
	for _, r := range []*domain.SettlementResult{second, late} {
		if r.Settled || r.Order.Status != domain.PaymentPaid || r.Order.CreditGrantStatus != domain.CreditGrantPending {
			t.Fatalf("later events never act again: %+v", r)
		}
	}
	if _, start2, _ := e.subscription(); !start2.Equal(start1) {
		t.Fatal("a second event must not reset the subscription period")
	}
	if replay := e.apply(cb(o, "e1", 0)); replay.Settled {
		t.Fatal("the same event key is deduplicated")
	}
	if e.notifier.settled.Load() != 1 {
		t.Fatal("no extra notification for later events")
	}
}

func TestConcurrentCallbacksSettleExactlyOnce(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(10))
	o := e.order(plan, "payos", "200000"+uuid.NewString()[:6], 100_000, 10, time.Now())
	var wg sync.WaitGroup
	var settled atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := e.repo.ApplyPaymentCallback(context.Background(), cb(o, "par-"+uuid.NewString(), 0))
			if err == nil && r.Settled {
				settled.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if settled.Load() != 1 || e.notifier.settled.Load() != 1 {
		t.Fatalf("exactly one concurrent callback settles: settled=%d notified=%d", settled.Load(), e.notifier.settled.Load())
	}
}

func TestLatePaymentSettlesExpiredAndFailedOrders(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))

	expired := e.order(plan, "payos", "300000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.exec(`UPDATE payment_orders SET expires_at = now() - interval '1 hour' WHERE id = $1`, expired.ID)
	if n, err := e.repo.ExpirePendingOrders(context.Background(), time.Now()); err != nil || n < 1 {
		t.Fatalf("an unpaid order past its expiry becomes expired: %d %v", n, err)
	}
	r := e.apply(cb(expired, "late-ok", 0))
	if !r.Settled || r.Order.Status != domain.PaymentPaid || !r.Order.PaidAfterExpiry || r.Order.CreditGrantStatus != domain.CreditGrantPending {
		t.Fatalf("money that arrives after expiry is settled and flagged: %+v", r.Order)
	}

	failedThenPaid := e.order(plan, "payos", "310000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	if r := e.apply(cb(failedThenPaid, "f1", 1)); r.Settled || r.Order.Status != domain.PaymentFailed {
		t.Fatalf("a failure event fails an unsettled pending order: %+v", r.Order)
	}
	r = e.apply(cb(failedThenPaid, "f2-ok", 0))
	if !r.Settled || r.Order.Status != domain.PaymentPaid || r.Order.PaidAfterExpiry {
		t.Fatalf("success after a failure settles without the expiry flag: %+v", r.Order)
	}

	cancelled := e.order(plan, "payos", "320000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.exec(`UPDATE payment_orders SET status = 'cancelled' WHERE id = $1`, cancelled.ID)
	if r := e.apply(cb(cancelled, "c-ok", 0)); !r.Settled || !r.Order.PaidAfterExpiry {
		t.Fatalf("money for a cancelled link is still recorded and flagged: %+v", r.Order)
	}
}

func TestPlanWithoutCreditNeedsNoGrantAndAmountMismatchIsRefused(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("nocredit", 50_000, nil)
	o := e.order(plan, "momo", "LIVENTO"+strings.ToUpper(uuid.NewString()[:8]), 50_000, 0, time.Now())
	if r := e.apply(cb(o, "m1", 0)); !r.Settled || r.Order.CreditGrantStatus != domain.CreditGrantNone || r.Order.CreditGrantMS != 0 {
		t.Fatalf("a plan without credit never queues a grant: %+v", r.Order)
	}
	bad := e.order(plan, "momo", "LIVENTO"+strings.ToUpper(uuid.NewString()[:8]), 50_000, 0, time.Now())
	wrong := cb(bad, "m-bad", 0)
	wrong.AmountVND = 1_000
	if _, err := e.repo.ApplyPaymentCallback(context.Background(), wrong); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("a callback for another amount is refused: %v", err)
	}
}

func TestCreditIsFrozenAtCheckoutAndSurvivesPlanEdits(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("edit", 100_000, intp(60))
	o := e.order(plan, "payos", "400000"+uuid.NewString()[:6], 100_000, 60, time.Now())
	e.exec(`UPDATE service_plans SET live_credit_minutes = 999, catalog_version = catalog_version + 1 WHERE id = $1`, plan)
	r := e.apply(cb(o, "frozen", 0))
	if r.Order.CreditGrantMS != 3_600_000 || r.Order.GrantKey != "order:"+o.ID {
		t.Fatalf("the order keeps the credit and key frozen at checkout: %+v", r.Order)
	}
}

// API-6: code, period, plan snapshot, entitlements and catalog version are frozen on the order at
// checkout; an order without the snapshot (created before migration 000095) still settles from the
// current plan.
func TestPlanSnapshotIsFrozenAtCheckoutAndLegacyOrdersFallBack(t *testing.T) {
	ctx := context.Background()
	editPlan := func(e *settleEnv, plan string) (code string) {
		e.t.Helper()
		if err := e.pool.QueryRow(ctx, `UPDATE service_plans SET code = code || '-ed', name = 'edited', entitlements = '{"ai_hosts": 9}'::jsonb,
			billing_period_unit = 'day', billing_period_count = 3, catalog_version = catalog_version + 1 WHERE id = $1 RETURNING code`, plan).Scan(&code); err != nil {
			e.t.Fatal(err)
		}
		return code
	}
	planCode := func(e *settleEnv, plan string) (code string) {
		e.t.Helper()
		if err := e.pool.QueryRow(ctx, `SELECT code FROM service_plans WHERE id = $1`, plan).Scan(&code); err != nil {
			e.t.Fatal(err)
		}
		return code
	}
	subscription := func(e *settleEnv) (code, name, hosts string, version int, monthly, threeDays bool) {
		e.t.Helper()
		if err := e.pool.QueryRow(ctx, `
			SELECT plan_code_snapshot, plan_snapshot->>'name', entitlements_snapshot->>'ai_hosts', plan_catalog_version,
			       current_period_end = current_period_start + interval '1 month',
			       current_period_end = current_period_start + interval '3 days'
			FROM customer_subscriptions WHERE tenant_id = $1`, e.tenant).Scan(&code, &name, &hosts, &version, &monthly, &threeDays); err != nil {
			e.t.Fatal(err)
		}
		return
	}

	e := newSettleEnv(t)
	plan := e.plan("snap", 100_000, nil)
	e.exec(`UPDATE service_plans SET entitlements = '{"ai_hosts": 1}'::jsonb WHERE id = $1`, plan)
	original := planCode(e, plan)
	o := e.order(plan, "payos", "600000"+uuid.NewString()[:6], 100_000, 0, time.Now())
	editPlan(e, plan)
	r := e.apply(cb(o, "snap", 0))
	if !r.Settled || r.Order.PlanCode != original {
		t.Fatalf("the order settles and reports the code frozen at checkout (%s): %+v", original, r.Order)
	}
	if code, name, hosts, version, monthly, _ := subscription(e); code != original || !strings.HasPrefix(name, "snap-") || hosts != "1" || version != 1 || !monthly {
		t.Fatalf("the subscription must get what was frozen at checkout: code=%q name=%q ai_hosts=%q version=%d monthly=%v", code, name, hosts, version, monthly)
	}
	used, err := e.repo.ConsumeEntitlement(ctx, e.tenant, "ai_hosts", "snap-entitlement-"+runID, 1)
	if err != nil || used.PlanCode != original || used.PlanCatalogVersion != 1 || used.LimitQuantity != 1 || !used.Allowed {
		t.Fatalf("entitlement accounting is keyed on the frozen code, version and limit: %+v %v", used, err)
	}

	legacy := newSettleEnv(t)
	oldPlan := legacy.plan("legacy-snap", 100_000, nil)
	lo := legacy.order(oldPlan, "payos", "610000"+uuid.NewString()[:6], 100_000, 0, time.Now())
	// a row as the pre-000095 code left it: no snapshot
	legacy.exec(`UPDATE payment_orders SET frozen_period_unit = NULL, frozen_period_count = NULL, frozen_plan_snapshot = NULL,
		frozen_entitlements = NULL WHERE id = $1`, lo.ID)
	edited := editPlan(legacy, oldPlan)
	if r := legacy.apply(cb(lo, "legacy-snap", 0)); !r.Settled || r.Order.PlanCode != edited {
		t.Fatalf("an order without a snapshot still settles: %+v", r.Order)
	}
	if code, name, hosts, version, _, threeDays := subscription(legacy); code != edited || name != "edited" || hosts != "9" || version != 2 || !threeDays {
		t.Fatalf("an order without a snapshot settles from the current plan: code=%q name=%q ai_hosts=%q version=%d threeDays=%v", code, name, hosts, version, threeDays)
	}
}

// API-6: checkout reads the plan, then inserts the order. A plan edited in between must not produce an
// order that mixes two plan states: the insert is refused (ErrPlanChanged, nothing written) until the
// order is built from the current plan, and then price, credit, version and benefits all match it.
func TestCheckoutInsertRefusesAPlanEditedAfterTheRead(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("race", 100_000, intp(60))
	e.exec(`UPDATE service_plans SET entitlements = '{"ai_hosts": 1}'::jsonb WHERE id = $1`, plan)
	build := func(amount int64, minutes, version int) *domain.PaymentOrder {
		id := uuid.NewString()
		return &domain.PaymentOrder{
			ID: id, TenantID: e.tenant, UserID: e.user, PlanID: plan, Provider: "payos",
			ProviderOrderID: "620000" + uuid.NewString()[:6], IdempotencyKey: "idem-" + uuid.NewString(), AmountVND: amount,
			ExpiresAt: time.Now().Add(15 * time.Minute), PlanCatalogVersion: version, ProductKind: "plan",
			CreditGrantMS: int64(minutes) * 60_000, GrantKey: "order:" + id, GrantReason: "plan purchase",
		}
	}
	orders := func(id string) int {
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM payment_orders WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// read at version 1, then the catalog changes price, credit, benefits and period before the insert
	stale := build(100_000, 60, 1)
	e.exec(`UPDATE service_plans SET amount_vnd = 120000, original_amount_vnd = 120000, live_credit_minutes = 90,
		entitlements = '{"ai_hosts": 9}'::jsonb, billing_period_unit = 'day', billing_period_count = 3,
		catalog_version = catalog_version + 1 WHERE id = $1`, plan)
	if err := e.repo.CreatePaymentOrder(ctx, stale); !errors.Is(err, domain.ErrPlanChanged) || orders(stale.ID) != 0 {
		t.Fatalf("a plan edited after the read must refuse the insert and write nothing: %v", err)
	}
	// the new price with the old version is refused too: every frozen field must match one plan state
	if err := e.repo.CreatePaymentOrder(ctx, build(120_000, 90, 1)); !errors.Is(err, domain.ErrPlanChanged) {
		t.Fatalf("a version mismatch alone must refuse the insert: %v", err)
	}

	fresh := build(120_000, 90, 2) // read again
	if err := e.repo.CreatePaymentOrder(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	var amount, credit int64
	var version, count int
	var unit, hosts string
	if err := e.pool.QueryRow(ctx, `SELECT amount_vnd, credit_grant_ms, plan_catalog_version, frozen_period_unit, frozen_period_count,
		frozen_entitlements->>'ai_hosts' FROM payment_orders WHERE id = $1`, fresh.ID).Scan(&amount, &credit, &version, &unit, &count, &hosts); err != nil {
		t.Fatal(err)
	}
	if amount != 120_000 || credit != 5_400_000 || version != 2 || unit != "day" || count != 3 || hosts != "9" {
		t.Fatalf("price, credit, version and benefits come from one plan state: %d %d %d %s %d %s", amount, credit, version, unit, count, hosts)
	}
}

func TestAnOlderOrderSettlingLateNeverOverwritesANewerPlan(t *testing.T) {
	e := newSettleEnv(t)
	oldPlan := e.plan("old", 100_000, nil)
	newPlan := e.plan("new", 200_000, nil)
	older := e.order(oldPlan, "payos", "500000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-2*time.Hour))
	newer := e.order(newPlan, "payos", "510000"+uuid.NewString()[:6], 200_000, 0, time.Now().Add(-1*time.Hour))
	e.apply(cb(newer, "n1", 0))
	e.apply(cb(older, "o1", 0)) // the older payment is confirmed later
	if planID, _, _ := e.subscription(); planID != newPlan {
		t.Fatalf("the subscription must stay on the newer purchase, got %s want %s", planID, newPlan)
	}
}

func TestLegacyPaidOrdersAreBackfilledAndNeverReSettled(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("legacy", 80_000, nil)
	o := e.order(plan, "momo", "LIVENTO"+strings.ToUpper(uuid.NewString()[:8]), 80_000, 0, time.Now())
	// A row as the old code left it: paid, no settlement marker.
	e.exec(`UPDATE payment_orders SET status = 'paid', paid_at = now(), settled_at = NULL WHERE id = $1`, o.ID)

	// Run the backfill statement exactly as written in the migration.
	raw, err := os.ReadFile("../../../../migrations/000054_payos_credit_settlement.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	stmt := regexp.MustCompile(`(?s)UPDATE payment_orders\s+SET settled_at.*?;`).FindString(string(raw))
	if stmt == "" {
		t.Fatal("backfill statement not found in the migration")
	}
	// Since 000121 an order can only become settled together with its settlement movement (checked at commit), so the
	// 000054 backfill is replayed with the 000121 movement backfill in one transaction, as a fresh database applies them.
	raw121, err := os.ReadFile("../../../../migrations/000121_finance_foundation.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	tryFn := regexp.MustCompile(`(?s)CREATE OR REPLACE FUNCTION pg_temp\.finance_try_vn_timestamp.*?END; \$\$;`).FindString(string(raw121))
	backfill := regexp.MustCompile(`(?s)WITH settled AS \(.*?ORDER BY c\.settled_at, c\.id;`).FindString(string(raw121))
	if tryFn == "" || backfill == "" {
		t.Fatal("000121 backfill statements not found in the migration")
	}
	conn, err := e.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{tryFn, stmt, backfill} {
		if _, err := tx.Exec(context.Background(), s); err != nil {
			t.Fatalf("legacy backfill replay: %v", err)
		}
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("legacy backfill replay commit: %v", err)
	}
	conn.Release()
	var provenance, source string
	if err := e.pool.QueryRow(context.Background(), `SELECT provenance, effective_at_source FROM finance_money_movements WHERE order_id = $1 AND kind = 'settlement'`, o.ID).Scan(&provenance, &source); err != nil ||
		provenance != "legacy_backfill" || source != "legacy_settled_at" {
		t.Fatalf("the legacy order gets exactly one legacy settlement movement: %q %q %v", provenance, source, err)
	}
	var settled *time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT settled_at FROM payment_orders WHERE id = $1`, o.ID).Scan(&settled); err != nil || settled == nil {
		t.Fatalf("a legacy paid order is marked settled by the migration: %v %v", settled, err)
	}
	_, _, found := e.subscription()
	r := e.apply(cb(o, "momo-late-ipn", 0))
	if r.Settled || r.Order.CreditGrantStatus != domain.CreditGrantNone {
		t.Fatalf("a late callback for a legacy paid order must not settle it again: %+v", r.Order)
	}
	if _, _, nowFound := e.subscription(); nowFound != found {
		t.Fatal("no subscription is created or extended for an already paid legacy order")
	}
}

func TestSettlementRollsBackWhenTheNotificationCannotBeWritten(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	o := e.order(plan, "payos", "600000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.notifier.err = errors.New("outbox unavailable")
	if _, err := e.repo.ApplyPaymentCallback(context.Background(), cb(o, "nr1", 0)); err == nil {
		t.Fatal("a settlement without its notification intent must fail")
	}
	got, err := e.repo.GetPaymentOrder(context.Background(), e.tenant, o.ID)
	if err != nil || got.Status != domain.PaymentPending || got.SettledAt != nil {
		t.Fatalf("the order stays unsettled so the provider can retry: %+v %v", got, err)
	}
	e.notifier.err = nil
	if r := e.apply(cb(o, "nr1", 0)); !r.Settled {
		t.Fatal("the same event settles once the notification can be written (the event row rolled back too)")
	}
}

func TestCreditGrantClaimRetryAndOperatorResume(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	o := e.order(plan, "payos", "700000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.apply(cb(o, "g1", 0))
	ctx := context.Background()

	claimed, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute)
	if err != nil || claimed.GrantKey != "order:"+o.ID || claimed.CreditGrantMS != 300_000 {
		t.Fatalf("claim returns the frozen payload: %+v %v", claimed, err)
	}
	if _, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a held grant cannot be claimed twice: %v", err)
	}
	if err := e.repo.MarkCreditGrantAttempt(ctx, o.ID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ := e.repo.GetPaymentOrder(ctx, e.tenant, o.ID)
	if got.CreditGrantStatus != domain.CreditGrantFailed {
		t.Fatalf("a parked grant is failed: %+v", got)
	}
	due, err := e.repo.ClaimDueCreditGrants(ctx, 50, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range due {
		if d.ID == o.ID {
			t.Fatal("the worker never retries a parked grant on its own")
		}
	}
	if err := e.repo.ResetCreditGrantForRetry(ctx, o.ID, "ops:anh"); err != nil {
		t.Fatal(err)
	}
	re, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute)
	if err != nil || re.GrantKey != claimed.GrantKey || re.CreditGrantMS != claimed.CreditGrantMS {
		t.Fatalf("the operator retry reuses the SAME key and payload: %+v %v", re, err)
	}
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	if e.notifier.granted.Load() != 1 {
		t.Fatalf("the credit_granted intent is written once, in the transaction that marks it: %d", e.notifier.granted.Load())
	}
	got, _ = e.repo.GetPaymentOrder(ctx, e.tenant, o.ID)
	if got.CreditGrantStatus != domain.CreditGrantGranted || got.CreditGrantedAt == nil {
		t.Fatalf("granted: %+v", got)
	}
	if err := e.repo.ResetCreditGrantForRetry(ctx, o.ID, "ops:anh"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("only a failed grant can be resumed: %v", err)
	}
}

func TestWorkersNeverClaimTheSameGrantTwice(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	var ids []string
	for i := 0; i < 5; i++ {
		o := e.order(plan, "payos", "800000"+uuid.NewString()[:6], 100_000, 5, time.Now())
		e.apply(cb(o, "w"+uuid.NewString(), 0))
		ids = append(ids, o.ID)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			orders, err := e.repo.ClaimDueCreditGrants(context.Background(), 100, time.Minute)
			if err != nil {
				return
			}
			mu.Lock()
			for _, o := range orders {
				seen[o.ID]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if seen[id] != 1 {
			t.Fatalf("order %s claimed %d times, want exactly once", id, seen[id])
		}
	}
}

func TestReconciliationFindsUnsettledOrdersIncludingExpiredOnes(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, nil)
	ctx := context.Background()
	pending := e.order(plan, "payos", "900000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-10*time.Minute))
	expired := e.order(plan, "payos", "910000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-20*time.Minute))
	e.exec(`UPDATE payment_orders SET status = 'expired' WHERE id = $1`, expired.ID)
	settled := e.order(plan, "payos", "920000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-5*time.Minute))
	e.apply(cb(settled, "s", 0))
	ancient := e.order(plan, "payos", "930000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-30*24*time.Hour))

	got, err := e.repo.ClaimOrdersToReconcile(ctx, "payos", 7*24*time.Hour, time.Minute, 50)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, o := range got {
		have[o.ID] = true
	}
	if !have[pending.ID] || !have[expired.ID] || have[settled.ID] || have[ancient.ID] {
		t.Fatalf("pending and expired orders are checked; settled and out-of-window ones are not: %v", have)
	}
	again, _ := e.repo.ClaimOrdersToReconcile(ctx, "payos", 7*24*time.Hour, time.Minute, 50)
	for _, o := range again {
		if o.ID == pending.ID || o.ID == expired.ID {
			t.Fatal("an order checked a moment ago is not checked again inside the minimum gap")
		}
	}
}

func (e *settleEnv) subscriptionEnd() time.Time {
	e.t.Helper()
	var end time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT current_period_end FROM customer_subscriptions WHERE tenant_id = $1`, e.tenant).Scan(&end); err != nil {
		e.t.Fatal(err)
	}
	return end
}

func (e *settleEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestPaidTimeAccumulatesAcrossPurchasesAndLateOlderOrdersStillAddTime(t *testing.T) {
	e := newSettleEnv(t)
	basic := e.plan("basic", 100_000, nil)
	pro := e.plan("pro", 300_000, nil)

	first := e.order(basic, "payos", "1100000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-3*time.Hour))
	e.apply(cb(first, "a1", 0))
	_, start1, _ := e.subscription()
	end1 := e.subscriptionEnd()
	if d := end1.Sub(start1); d < 27*24*time.Hour || d > 32*24*time.Hour {
		t.Fatalf("one purchase buys about one month: %v", d)
	}

	second := e.order(pro, "payos", "1110000"+uuid.NewString()[:6], 300_000, 0, time.Now().Add(-2*time.Hour))
	e.apply(cb(second, "a2", 0))
	planID, start2, _ := e.subscription()
	end2 := e.subscriptionEnd()
	if planID != pro || !start2.Equal(start1) || end2.Sub(end1) < 27*24*time.Hour {
		t.Fatalf("buying again mid-period keeps the paid time and adds a month (plan %s start %v end %v->%v)", planID, start2, end1, end2)
	}

	// An OLDER order that is confirmed late adds its time but never replaces the newer plan.
	older := e.order(basic, "payos", "1120000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-5*time.Hour))
	e.apply(cb(older, "a3", 0))
	planID, _, _ = e.subscription()
	end3 := e.subscriptionEnd()
	if planID != pro || end3.Sub(end2) < 27*24*time.Hour {
		t.Fatalf("a late older payment contributes time and keeps the newer plan: plan %s end %v->%v", planID, end2, end3)
	}
}

func TestConcurrentSettlementsOfOneTenantKeepTheNewestPlanAndAllTheTime(t *testing.T) {
	for round := 0; round < 12; round++ {
		e := newSettleEnv(t)
		older := e.plan("older", 100_000, nil)
		newer := e.plan("newer", 200_000, nil)
		o1 := e.order(older, "payos", "1200000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-2*time.Hour))
		o2 := e.order(newer, "payos", "1210000"+uuid.NewString()[:6], 200_000, 0, time.Now().Add(-1*time.Hour))
		var wg sync.WaitGroup
		for _, o := range []*domain.PaymentOrder{o1, o2} {
			wg.Add(1)
			go func(o *domain.PaymentOrder) {
				defer wg.Done()
				if _, err := e.repo.ApplyPaymentCallback(context.Background(), cb(o, "c-"+o.ID, 0)); err != nil {
					t.Error(err)
				}
			}(o)
		}
		wg.Wait()
		planID, start, _ := e.subscription()
		if planID != newer {
			t.Fatalf("round %d: the newer order's plan must win whatever the commit order, got %s", round, planID)
		}
		if d := e.subscriptionEnd().Sub(start); d < 55*24*time.Hour {
			t.Fatalf("round %d: both purchases add their month: %v", round, d)
		}
	}
}

func TestEqualCreationTimesAreOrderedByOrderId(t *testing.T) {
	for round := 0; round < 8; round++ {
		e := newSettleEnv(t)
		pa := e.plan("pa", 100_000, nil)
		pb := e.plan("pb", 200_000, nil)
		same := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
		o1 := e.order(pa, "payos", "1300000"+uuid.NewString()[:6], 100_000, 0, same)
		o2 := e.order(pb, "payos", "1310000"+uuid.NewString()[:6], 200_000, 0, same)
		winner := pa
		if o2.ID > o1.ID { // the tie-break is the larger order id
			winner = pb
		}
		var wg sync.WaitGroup
		for _, o := range []*domain.PaymentOrder{o1, o2} {
			wg.Add(1)
			go func(o *domain.PaymentOrder) {
				defer wg.Done()
				if _, err := e.repo.ApplyPaymentCallback(context.Background(), cb(o, "t-"+o.ID, 0)); err != nil {
					t.Error(err)
				}
			}(o)
		}
		wg.Wait()
		if planID, _, _ := e.subscription(); planID != winner {
			t.Fatalf("round %d: equal timestamps must resolve deterministically to the larger order id", round)
		}
	}
}

func TestACallbackForAnotherPaymentLinkIsRefusedAndTheSavedLinkIsKept(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	o := e.order(plan, "payos", "1400000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	if err := e.repo.SetPaymentCheckout(context.Background(), o.ID, "https://pay.example/x", "saved-link"); err != nil {
		t.Fatal(err)
	}
	wrong := cb(o, "l1", 0)
	wrong.PaymentLinkID = "other-link"
	if _, err := e.repo.ApplyPaymentCallback(context.Background(), wrong); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("another payment link is refused: %v", err)
	}
	right := cb(o, "l2", 0)
	right.PaymentLinkID = "saved-link"
	if r := e.apply(right); !r.Settled || r.Order.ProviderPaymentLinkID != "saved-link" {
		t.Fatalf("the matching link settles and the saved identity is unchanged: %+v", r.Order)
	}
	found, err := e.repo.FindPaymentOrderByProvider(context.Background(), "payos", o.ProviderOrderID)
	if err != nil || found.ID != o.ID {
		t.Fatalf("lookup by provider id: %+v %v", found, err)
	}
	if _, err := e.repo.FindPaymentOrderByProvider(context.Background(), "payos", "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestMoneyTrailRecordsSettlementGrantAndWhoRetried(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	o := e.order(plan, "payos", "1500000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.apply(cb(o, "ev1", 0))
	ctx := context.Background()
	if err := e.repo.MarkCreditGrantAttempt(ctx, o.ID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.ResetCreditGrantForRetry(ctx, o.ID, "ops:anh"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	for event, actor := range map[string]string{"settled": "system", "credit_grant_parked": "system", "credit_grant_retry_requested": "ops:anh", "credit_granted": "system"} {
		if n := e.count(`SELECT count(*) FROM payment_order_events WHERE order_id = $1 AND event = $2 AND actor = $3`, o.ID, event, actor); n != 1 {
			t.Fatalf("event %s by %s recorded %d times, want 1", event, actor, n)
		}
	}
	if _, err := e.pool.Exec(ctx, `UPDATE payment_order_events SET actor = 'x' WHERE order_id = $1`, o.ID); err == nil {
		t.Fatal("the money trail is append-only")
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM payment_order_events WHERE order_id = $1`, o.ID); err == nil {
		t.Fatal("the money trail cannot be deleted")
	}
}

func TestAClaimLapsesAndTheGrantIsReclaimedByAnotherWorker(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	o := e.order(plan, "payos", "1600000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.apply(cb(o, "ls", 0))
	ctx := context.Background()
	if _, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Second); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a live claim blocks another worker: %v", err)
	}
	time.Sleep(1300 * time.Millisecond) // the first worker crashed: its lease lapses
	if _, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute); err != nil {
		t.Fatalf("after the lease lapses the grant is claimed again (the grant key makes the repeat harmless): %v", err)
	}
}

func TestMarkingGrantedRollsBackWhenTheNotificationCannotBeWritten(t *testing.T) {
	e := newSettleEnv(t)
	plan := e.plan("credit", 100_000, intp(5))
	o := e.order(plan, "payos", "1700000"+uuid.NewString()[:6], 100_000, 5, time.Now())
	e.apply(cb(o, "nm", 0))
	ctx := context.Background()
	if _, err := e.repo.ClaimCreditGrant(ctx, o.ID, time.Minute); err != nil {
		t.Fatal(err)
	}
	e.notifier.err = errors.New("outbox unavailable")
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err == nil {
		t.Fatal("a granted mark without its notification intent must fail")
	}
	got, _ := e.repo.GetPaymentOrder(ctx, e.tenant, o.ID)
	if got.CreditGrantStatus != domain.CreditGrantPending || got.CreditGrantedAt != nil {
		t.Fatalf("the order stays pending so the replay can record it later: %+v", got)
	}
	if n := e.count(`SELECT count(*) FROM payment_order_events WHERE order_id = $1 AND event = 'credit_granted'`, o.ID); n != 0 {
		t.Fatal("no event for a rolled back mark")
	}
	e.notifier.err = nil
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
}

// The race: the older order decides "I am the newest" before the newer one has committed, then the
// newer one settles, then the older one writes. Without per-tenant serialization the older plan would
// overwrite the newer one. The test is driven by barriers, not sleeps: it proves the older transaction
// reached the seam and that the newer one is really waiting on the tenant advisory lock before the
// older one is released.
func TestAnOlderSettlementThatDecidedEarlyCannotOverwriteTheNewerPlan(t *testing.T) {
	e := newSettleEnv(t)
	olderPlan := e.plan("older", 100_000, nil)
	newerPlan := e.plan("newer", 200_000, nil)
	older := e.order(olderPlan, "payos", "1800000"+uuid.NewString()[:6], 100_000, 0, time.Now().Add(-2*time.Hour))
	newer := e.order(newerPlan, "payos", "1810000"+uuid.NewString()[:6], 200_000, 0, time.Now().Add(-1*time.Hour))
	reached := make(chan struct{})
	release := make(chan struct{})
	e.repo.afterLatestCheck = func(id string) {
		if id == older.ID {
			close(reached)
			<-release // the older settlement has decided and now waits
		}
	}
	var wg sync.WaitGroup
	run := func(o *domain.PaymentOrder, event string) {
		defer wg.Done()
		if _, err := e.repo.ApplyPaymentCallback(context.Background(), cb(o, event, 0)); err != nil {
			t.Error(err)
		}
	}
	wg.Add(1)
	go run(older, "race-old")
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the older settlement never reached its decision point")
	}
	wg.Add(1)
	go run(newer, "race-new")
	// The newer settlement must now be blocked on the tenant advisory lock held by the older one.
	deadline := time.Now().Add(10 * time.Second)
	for e.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`) == 0 {
		if time.Now().After(deadline) {
			close(release)
			wg.Wait()
			t.Fatal("the newer settlement is not waiting on the tenant lock: the serialization is not in effect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	close(release)
	wg.Wait()
	if planID, _, _ := e.subscription(); planID != newerPlan {
		t.Fatalf("the newer plan must survive an older settlement that decided earlier, got %s", planID)
	}
}

// Subscription arithmetic for every kind of existing subscription.
func TestSettlementExtendsOrRestartsTheSubscriptionByItsState(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		startAgo   string // interval before now
		endIn      string // interval after now; "" = NULL end
		keepsStart bool
		minDays    float64 // minimum days from now to the new end
		maxDays    float64
	}{
		{"active with time left keeps its start and adds a month", "active", "10 days", "10 days", true, 38, 42},
		{"active and already expired restarts from now", "active", "40 days", "-5 days", false, 27, 32},
		{"active with no end restarts from now", "active", "40 days", "", false, 27, 32},
		{"cancelled with time left does not extend dead time", "cancelled", "10 days", "10 days", false, 27, 32},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newSettleEnv(t)
			base := e.plan("base", 100_000, nil)
			next := e.plan("next", 200_000, nil)
			endExpr := "NULL"
			if tc.endIn != "" {
				endExpr = "now() + interval '" + tc.endIn + "'"
			}
			e.exec(`INSERT INTO customer_subscriptions (tenant_id, plan_id, status, provider, current_period_start, current_period_end,
			        plan_code_snapshot, plan_catalog_version, plan_snapshot, entitlements_snapshot)
			        VALUES ($1, $2, $3, 'momo', now() - interval '`+tc.startAgo+`', `+endExpr+`, 'base', 1, '{}'::jsonb, '{}'::jsonb)`, e.tenant, base, tc.status)
			var startBefore time.Time
			e.pool.QueryRow(context.Background(), `SELECT current_period_start FROM customer_subscriptions WHERE tenant_id = $1`, e.tenant).Scan(&startBefore)
			o := e.order(next, "payos", "1900000"+uuid.NewString()[:6], 200_000, 0, time.Now())
			e.apply(cb(o, "sub-"+o.ID, 0))
			planID, start, _ := e.subscription()
			days := time.Until(e.subscriptionEnd()).Hours() / 24
			if planID != next {
				t.Fatalf("the newest order's plan applies: %s", planID)
			}
			if tc.keepsStart != start.Equal(startBefore) {
				t.Fatalf("period start kept=%v want %v (%v -> %v)", start.Equal(startBefore), tc.keepsStart, startBefore, start)
			}
			if days < tc.minDays || days > tc.maxDays {
				t.Fatalf("new end is %.1f days away, want %v..%v", days, tc.minDays, tc.maxDays)
			}
			var status string
			e.pool.QueryRow(context.Background(), `SELECT status FROM customer_subscriptions WHERE tenant_id = $1`, e.tenant).Scan(&status)
			if status != "active" {
				t.Fatalf("a settled purchase leaves the subscription active: %s", status)
			}
		})
	}
}
