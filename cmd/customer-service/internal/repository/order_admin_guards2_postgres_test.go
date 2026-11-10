package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// A partly consumed MINUTES lot (live_credit_lots, key "grant:"+grant_key) refuses the refund; the override lets it through.
func TestAdminRefundIsRefusedWhenMinutesWereUsedUnlessAcknowledged(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("minutes-used", 100_000, intp(10))
	o := e.order(plan, "payos", "minutes-used-"+runID, 100_000, 10, time.Now())
	e.apply(cb(o, "paid-minutes-used", 0))
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO live_credit_lots (tenant_id, grant_key, granted_ms, remaining_ms, available_at) VALUES ($1, $2, 600000, 400000, now())`, e.tenant, "grant:order:"+o.ID)
	in := e.refundIn(o)
	_, _, err := e.repo.AdminBeginRefund(ctx, in)
	wantState(t, err, domain.RefundUnitsAlreadyUsed)
	in.AcknowledgeUsedUnits = true
	if first, _, err := e.repo.AdminBeginRefund(ctx, in); err != nil || first.MinutesGrantedMS != 600_000 {
		t.Fatalf("override: %+v %v", first, err)
	}
	// an untouched minutes lot needs no override
	o2 := e.order(plan, "payos", "minutes-fresh-"+runID, 100_000, 10, time.Now())
	e.apply(cb(o2, "paid-minutes-fresh", 0))
	_ = e.repo.MarkCreditGranted(ctx, o2.ID)
	e.exec(`INSERT INTO live_credit_lots (tenant_id, grant_key, granted_ms, remaining_ms, available_at) VALUES ($1, $2, 600000, 600000, now())`, e.tenant, "grant:order:"+o2.ID)
	if _, _, err := e.repo.AdminBeginRefund(ctx, e.refundIn(o2)); err != nil {
		t.Fatalf("untouched minutes: %v", err)
	}
}

// A cancelled media order whose units are not back in the lot yet (refund_state pending) still blocks; once returned it does not.
func TestAdminRefundIsRefusedWhileACancelledMediaOrderStillOwesItsUnits(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	o, lot := e.grantedWalletOrder("media-cancel", 15)
	id := e.mediaOrderOn(lot, "new", 5)
	e.exec(`UPDATE media_orders SET status = 'cancelled', refund_state = 'pending' WHERE id = $1`, id)
	in := e.refundIn(o)
	in.AcknowledgeUsedUnits = true
	_, _, err := e.repo.AdminBeginRefund(ctx, in)
	wantState(t, err, domain.RefundMediaOrderOpen)
	// the wallet returned the units (allocation refunded) and the order finished
	e.exec(`UPDATE unit_wallet_allocations SET refunded = amount WHERE tenant_id = $1 AND consume_key LIKE $2`, e.tenant, "media-order:"+id+":%")
	e.exec(`UPDATE media_orders SET refund_state = 'done' WHERE id = $1`, id)
	if _, _, err := e.repo.AdminBeginRefund(ctx, in); err != nil {
		t.Fatalf("returned units must not block: %v", err)
	}
}

// Only an OPERATOR cancel holds a late payment: a customer-cancelled or expired order still settles and grants.
func TestLatePaymentAfterCustomerCancelOrExpiryStillGrants(t *testing.T) {
	for _, status := range []string{"cancelled", "expired"} {
		e := newSettleEnv(t)
		plan := e.plan("late-"+status, 100_000, nil)
		e.exec(`UPDATE service_plans SET photo_units = 20, credit_validity_seconds = 2592000 WHERE id = $1`, plan)
		o := e.walletOrder(plan, 0, 20, 0)
		e.exec(`UPDATE payment_orders SET status = $2 WHERE id = $1`, o.ID, status)
		e.apply(cb(o, "late-"+status, 0))
		var grant string
		var afterExpiry bool
		if err := e.pool.QueryRow(context.Background(), `SELECT credit_grant_status, paid_after_expiry FROM payment_orders WHERE id = $1`, o.ID).Scan(&grant, &afterExpiry); err != nil {
			t.Fatal(err)
		}
		if grant != "pending" || !afterExpiry {
			t.Fatalf("%s: grant=%s paid_after_expiry=%v", status, grant, afterExpiry)
		}
	}
}
