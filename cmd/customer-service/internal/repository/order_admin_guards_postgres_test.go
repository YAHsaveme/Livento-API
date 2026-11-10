package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Refund guards (used units, open media order) and the late payment of an operator-cancelled order, on a real PostgreSQL
// (LIVENTO_M3_TEST_DATABASE_URL, skipped without it).

// grantedWalletOrder is a paid, granted order of 20 photo units whose lot exists in the wallet with `remaining` units left.
func (e *settleEnv) grantedWalletOrder(code string, remaining int) (*domain.PaymentOrder, string) {
	e.t.Helper()
	plan := e.plan(code, 100_000, nil)
	e.exec(`UPDATE service_plans SET photo_units = 20, credit_validity_seconds = 2592000 WHERE id = $1`, plan)
	o := e.walletOrder(plan, 0, 20, 0)
	e.apply(cb(o, "paid-"+code, 0))
	if err := e.repo.MarkCreditGranted(context.Background(), o.ID); err != nil {
		e.t.Fatal(err)
	}
	lot := uuid.NewString()
	e.exec(`INSERT INTO unit_wallet_lots (id, tenant_id, unit_kind, grant_key, granted, remaining) VALUES ($1, $2, 'photo', $3, 20, $4)`, lot, e.tenant, "order:"+o.ID, remaining)
	return o, lot
}

func (e *settleEnv) refundIn(o *domain.PaymentOrder) domain.OrderRefundInput {
	return domain.OrderRefundInput{OrderID: o.ID, Operator: "op-1", Reason: "customer asked for the money back", ProviderReference: "BANK-REF-9", AmountVND: 100_000}
}

// A media order debits through its consume_key; the allocation names the lot.
func (e *settleEnv) mediaOrderOn(lot, status string, units int) string {
	e.t.Helper()
	id := uuid.NewString()
	key := "media-order:" + id + ":1"
	refundState := ""
	if status == "cancelled" || status == "refunded" {
		refundState = "done"
	}
	e.exec(`INSERT INTO media_orders (id, tenant_id, created_by, order_type, quantity, units_charged, form, status, idempotency_key, request_hash, consume_key, refund_state)
		VALUES ($1, $2, $3, 'photo', $4, $4, '{}', $5, $6, 'h', $7, NULLIF($8, ''))`, id, e.tenant, e.user, units, status, "idem-"+id, key, refundState)
	e.exec(`INSERT INTO unit_wallet_allocations (tenant_id, consume_key, lot_id, amount) VALUES ($1, $2, $3, $4)`, e.tenant, key, lot, units)
	return id
}

func TestAdminRefundIsRefusedWhenUnitsWereUsedUnlessAcknowledged(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	o, _ := e.grantedWalletOrder("used", 15)
	in := e.refundIn(o)
	_, _, err := e.repo.AdminBeginRefund(ctx, in)
	wantState(t, err, domain.RefundUnitsAlreadyUsed)
	if n := e.count(`SELECT count(*) FROM payment_order_refunds WHERE order_id = $1`, o.ID); n != 0 {
		t.Fatalf("a refused refund records nothing: %d", n)
	}
	in.AcknowledgeUsedUnits = true
	first, replayed, err := e.repo.AdminBeginRefund(ctx, in)
	if err != nil || replayed || first.State != domain.OrderRefundPending || first.ProviderReference == nil || *first.ProviderReference != "BANK-REF-9" {
		t.Fatalf("override: %+v %v", first, err)
	}
	got := e.eventsOf(o.ID)
	if got[len(got)-1] != "refund_requested" {
		t.Fatalf("events %v", got)
	}
	var detail string
	_ = e.pool.QueryRow(ctx, `SELECT detail FROM payment_order_events WHERE order_id = $1 AND event = 'refund_requested'`, o.ID).Scan(&detail)
	if detail != "amount_vnd=100000 used_units_override" {
		t.Fatalf("the override is recorded in the event: %q", detail)
	}
	done, err := e.repo.AdminFinishRefund(ctx, o.ID, 0, 15, 0)
	if err != nil || done.State != domain.OrderRefunded || *done.PhotoRecovered != 15 {
		t.Fatalf("partial clawback: %+v %v", done, err)
	}
	// replay (without the flag) stays idempotent and returns the first record
	again, replayed, err := e.repo.AdminBeginRefund(ctx, e.refundIn(o))
	if err != nil || !replayed || again.State != domain.OrderRefunded {
		t.Fatalf("replay: %+v %v", again, err)
	}
}

func TestAdminRefundOfAnUntouchedGrantNeedsNoOverride(t *testing.T) {
	e := newSettleEnv(t)
	o, _ := e.grantedWalletOrder("untouched", 20)
	if _, _, err := e.repo.AdminBeginRefund(context.Background(), e.refundIn(o)); err != nil {
		t.Fatal(err)
	}
}

func TestAdminRefundIsRefusedWhileAMediaOrderOfThatGrantIsOpen(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	o, lot := e.grantedWalletOrder("media", 15)
	open := e.mediaOrderOn(lot, "in_progress", 5)
	in := e.refundIn(o)
	for _, ack := range []bool{false, true} {
		in.AcknowledgeUsedUnits = ack
		_, _, err := e.repo.AdminBeginRefund(ctx, in)
		wantState(t, err, domain.RefundMediaOrderOpen)
	}
	// once the media order is delivered the override path works
	e.exec(`UPDATE media_orders SET status = 'delivered', delivered_at = now() WHERE id = $1`, open)
	if _, _, err := e.repo.AdminBeginRefund(ctx, in); err != nil {
		t.Fatalf("delivered media order must not block: %v", err)
	}
}

// The link is per lot: an open media order paid from ANOTHER order's lot does not block this refund.
func TestAdminRefundIgnoresOpenMediaOrdersOfOtherGrants(t *testing.T) {
	e := newSettleEnv(t)
	o, _ := e.grantedWalletOrder("media-a", 20)
	_, otherLot := e.grantedWalletOrder("media-b", 19)
	e.mediaOrderOn(otherLot, "new", 1)
	if _, _, err := e.repo.AdminBeginRefund(context.Background(), e.refundIn(o)); err != nil {
		t.Fatal(err)
	}
}

func TestAdminRefundIsRefusedWhileAMediaChargeIsInFlight(t *testing.T) {
	e := newSettleEnv(t)
	o, lot := e.grantedWalletOrder("intent", 19)
	id, key := uuid.NewString(), "media-order:x:1"
	e.exec(`INSERT INTO media_order_intents (order_id, attempt, tenant_id, idempotency_key, request_hash, actor, amount, consume_key, unit_kind, state)
		VALUES ($1, 1, $2, 'idem-intent-1', 'h', 'u', 1, $3, 'photo', 'consumed')`, id, e.tenant, key)
	e.exec(`INSERT INTO unit_wallet_allocations (tenant_id, consume_key, lot_id, amount) VALUES ($1, $2, $3, 1)`, e.tenant, key, lot)
	in := e.refundIn(o)
	in.AcknowledgeUsedUnits = true
	_, _, err := e.repo.AdminBeginRefund(context.Background(), in)
	wantState(t, err, domain.RefundMediaOrderOpen)
}

// Money that arrives AFTER an operator cancelled the order is recorded but grants nothing: it waits for manual review.
func TestPaymentAfterOperatorCancelGrantsNothing(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("late-cancel", 100_000, nil)
	e.exec(`UPDATE service_plans SET photo_units = 20, credit_validity_seconds = 2592000 WHERE id = $1`, plan)
	o := e.walletOrder(plan, 0, 20, 0)
	if _, err := e.repo.AdminCancelOrder(ctx, o.ID, "op-1", "customer changed mind"); err != nil {
		t.Fatal(err)
	}
	res := e.apply(cb(o, "late-cancel-paid", 0))
	var status, grant string
	var afterExpiry bool
	if err := e.pool.QueryRow(ctx, `SELECT status, credit_grant_status, paid_after_expiry FROM payment_orders WHERE id = $1`, o.ID).Scan(&status, &grant, &afterExpiry); err != nil {
		t.Fatal(err)
	}
	if status != "paid" || !afterExpiry || grant != "none" || !res.Settled {
		t.Fatalf("status=%s paid_after_expiry=%v grant=%s settled=%v", status, afterExpiry, grant, res.Settled)
	}
	if _, _, found := e.subscription(); found {
		t.Fatal("a held payment must not activate a subscription")
	}
	if n := e.count(`SELECT count(*) FROM payment_orders WHERE credit_grant_status = 'pending' AND id = $1`, o.ID); n != 0 {
		t.Fatal("no grant may be queued")
	}
	var detail string
	_ = e.pool.QueryRow(ctx, `SELECT detail FROM payment_order_events WHERE order_id = $1 AND event = 'settled'`, o.ID).Scan(&detail)
	if got := e.eventsOf(o.ID); len(got) != 2 || got[0] != "cancelled_by_operator" || got[1] != "settled" || detail != "payos held_after_operator_cancel: no grant, review" {
		t.Fatalf("events %v detail %q", got, detail)
	}
	// the operator can now return the money: nothing was granted, so nothing to claw back and no override needed
	r, _, err := e.repo.AdminBeginRefund(ctx, domain.OrderRefundInput{OrderID: o.ID, Operator: "op", Reason: "paid after cancel", AmountVND: 100_000})
	if err != nil || r.MinutesGrantedMS != 0 || r.PhotoGranted != 0 {
		t.Fatalf("refund of a held payment: %+v %v", r, err)
	}
}
