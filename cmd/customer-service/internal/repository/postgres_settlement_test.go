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
	e.exec(stmt)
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
	if err := e.repo.ResetCreditGrantForRetry(ctx, o.ID); err != nil {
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
	if err := e.repo.ResetCreditGrantForRetry(ctx, o.ID); !errors.Is(err, domain.ErrNotFound) {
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
