package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Operator order commands (migration 000104) on a real PostgreSQL: LIVENTO_M3_TEST_DATABASE_URL, same suite as the settlement.

func (e *settleEnv) eventsOf(orderID string) []string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT event FROM payment_order_events WHERE order_id = $1::uuid ORDER BY id`, orderID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func wantState(t *testing.T, err error, code string) {
	t.Helper()
	var s *domain.OrderStateError
	if !errors.As(err, &s) || s.Code != code {
		t.Fatalf("want state error %s, got %v", code, err)
	}
}

func TestAdminCancelOnlyMovesAnUnpaidPendingOrderAndIsIdempotent(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("cancel", 100_000, nil)
	pending := e.order(plan, "payos", "cancel-"+runID, 100_000, 0, time.Now())
	if replayed, err := e.repo.AdminCancelOrder(ctx, pending.ID, "op-1", "customer asked"); err != nil || replayed {
		t.Fatalf("cancel: %v %v", replayed, err)
	}
	if replayed, err := e.repo.AdminCancelOrder(ctx, pending.ID, "op-2", "again"); err != nil || !replayed {
		t.Fatalf("a repeat must replay: %v %v", replayed, err)
	}
	if got := e.eventsOf(pending.ID); len(got) != 1 || got[0] != "cancelled_by_operator" {
		t.Fatalf("exactly one cancel event expected: %v", got)
	}
	var status string
	_ = e.pool.QueryRow(ctx, `SELECT status FROM payment_orders WHERE id=$1`, pending.ID).Scan(&status)
	if status != "cancelled" {
		t.Fatalf("status %s", status)
	}
	// A paid order cannot be cancelled; an order that expired on its own was not cancelled by an operator.
	paid := e.order(plan, "payos", "cancel-paid-"+runID, 100_000, 0, time.Now())
	e.apply(cb(paid, "paid-c", 0))
	_, err := e.repo.AdminCancelOrder(ctx, paid.ID, "op", "x")
	wantState(t, err, "ORDER_NOT_PENDING")
	expired := e.order(plan, "payos", "cancel-exp-"+runID, 100_000, 0, time.Now())
	e.exec(`UPDATE payment_orders SET status='expired' WHERE id=$1`, expired.ID)
	_, err = e.repo.AdminCancelOrder(ctx, expired.ID, "op", "x")
	wantState(t, err, "ORDER_NOT_PENDING")
	if _, err := e.repo.AdminCancelOrder(ctx, "00000000-0000-4000-8000-000000000001", "op", "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown order: %v", err)
	}
}

func TestAdminRefundRecordsOncePerOrderAndMakesPartialClawbackExplicit(t *testing.T) {
	e := newSettleEnv(t)
	ctx := context.Background()
	plan := e.plan("refund", 100_000, intp(10))
	o := e.order(plan, "payos", "refund-"+runID, 100_000, 10, time.Now())
	in := domain.OrderRefundInput{OrderID: o.ID, Operator: "op-1", Reason: "customer asked", ProviderReference: "BANK-REF-1", AmountVND: 100_000}
	if _, _, err := e.repo.AdminBeginRefund(ctx, in); err == nil {
		wantState(t, err, "ORDER_NOT_PAID")
	} else {
		wantState(t, err, "ORDER_NOT_PAID")
	}
	e.apply(cb(o, "paid-r", 0))
	// The grant is still queued: refunding now could race its delivery.
	_, _, err := e.repo.AdminBeginRefund(ctx, in)
	wantState(t, err, "ORDER_GRANT_UNSETTLED")
	if err := e.repo.MarkCreditGranted(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	bad := in
	bad.AmountVND = 100_001
	if _, _, err := e.repo.AdminBeginRefund(ctx, bad); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("amount above the order: %v", err)
	}
	first, replayed, err := e.repo.AdminBeginRefund(ctx, in)
	if err != nil || replayed || first.State != domain.OrderRefundPending || first.MinutesGrantedMS != 600_000 || first.TenantID != e.tenant ||
		first.GrantKey != "order:"+o.ID || first.ProviderReference == nil || *first.ProviderReference != "BANK-REF-1" {
		t.Fatalf("begin: %+v %v", first, err)
	}
	again, replayed, err := e.repo.AdminBeginRefund(ctx, domain.OrderRefundInput{OrderID: o.ID, Operator: "op-2", Reason: "other", AmountVND: 5_000})
	if err != nil || !replayed || again.Operator != "op-1" || again.AmountVND != 100_000 {
		t.Fatalf("a second command must return the first record untouched: %+v %v", again, err)
	}
	// Only 250 s of 600 s could be recovered: the refund finishes as an explicit partial.
	done, err := e.repo.AdminFinishRefund(ctx, o.ID, 250_000, 0)
	if err != nil || done.State != domain.OrderRefundedPart || done.MinutesRecoveredMS == nil || *done.MinutesRecoveredMS != 250_000 || done.CompletedAt == nil {
		t.Fatalf("finish: %+v %v", done, err)
	}
	if replay, err := e.repo.AdminFinishRefund(ctx, o.ID, 600_000, 0); err != nil || replay.State != domain.OrderRefundedPart || *replay.MinutesRecoveredMS != 250_000 {
		t.Fatalf("a finished refund must not change: %+v %v", replay, err)
	}
	if got := e.eventsOf(o.ID); got[len(got)-2] != "refund_requested" || got[len(got)-1] != "refunded" {
		t.Fatalf("event trail: %v", got)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE payment_order_refunds SET minutes_recovered_ms = 600000 WHERE order_id = $1`, o.ID); err == nil {
		t.Fatal("a finished refund must be immutable in the database")
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM payment_order_refunds WHERE order_id = $1`, o.ID); err == nil {
		t.Fatal("a refund must never be deleted")
	}
	// The order stays paid; the revenue view exposes the refund next to it.
	var status string
	_ = e.pool.QueryRow(ctx, `SELECT status FROM payment_orders WHERE id=$1`, o.ID).Scan(&status)
	if status != "paid" {
		t.Fatalf("a refunded order stays paid, got %s", status)
	}
	// Full recovery: state refunded.
	o2 := e.order(plan, "payos", "refund2-"+runID, 100_000, 10, time.Now())
	e.apply(cb(o2, "paid-r2", 0))
	_ = e.repo.MarkCreditGranted(ctx, o2.ID)
	if _, _, err := e.repo.AdminBeginRefund(ctx, domain.OrderRefundInput{OrderID: o2.ID, Operator: "op", Reason: "r", AmountVND: 40_000}); err != nil {
		t.Fatal(err)
	}
	full, err := e.repo.AdminFinishRefund(ctx, o2.ID, 600_000, 0)
	if err != nil || full.State != domain.OrderRefunded {
		t.Fatalf("full recovery: %+v %v", full, err)
	}
}
