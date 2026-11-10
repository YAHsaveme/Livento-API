package repository

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// Order-refund clawbacks (migration 000104) on a real PostgreSQL (LIVENTO_M5_TEST_DATABASE_URL, like the wallet suite).

func minuteClawbackErr(t *testing.T, e *noticeEnv, grantKey, request string, now time.Time) (usecase.ClawbackResult, error) {
	t.Helper()
	var out usecase.ClawbackResult
	err := NewPostgresLiveCreditRepository(e.pool).InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		if err := tx.LockTenant(context.Background()); err != nil {
			return err
		}
		var err error
		out, err = tx.(usecase.LiveCreditClawbackTx).ClawbackLot(context.Background(), grantKey, request, "operator", "order_refund", now)
		return err
	})
	return out, err
}

func minuteClawback(t *testing.T, e *noticeEnv, grantKey, request string, now time.Time) usecase.ClawbackResult {
	t.Helper()
	out, err := minuteClawbackErr(t, e, grantKey, request, now)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func lotMS(t *testing.T, e *noticeEnv, key string) (remaining int64, revoked bool) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(), `SELECT remaining_ms, revoked_at IS NOT NULL FROM live_credit_lots WHERE tenant_id=$1 AND grant_key=$2`, e.tenant, key).Scan(&remaining, &revoked); err != nil {
		t.Fatal(err)
	}
	return
}

func countRows(t *testing.T, e *noticeEnv, sql string, args ...any) (n int64) {
	t.Helper()
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return
}

func TestMinuteClawbackRefusesAnActiveTenantThenTakesTheSettledRemainder(t *testing.T) {
	e := newNoticeEnv(t, "")
	now := time.Now().UTC().Truncate(time.Second) // DB now() is the wall clock; never pin a calendar date
	expiry := now.Add(24 * time.Hour).Format(time.RFC3339)
	repo := NewPostgresLiveCreditRepository(e.pool)
	grant := func(key string, ms int64, exp string) {
		err := repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
			_, err := tx.InsertEntry(context.Background(), e.tenant, usecase.LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: ms, ReasonCode: "order", ActorID: "system",
				IdempotencyKey: "grant:" + key, Basis: map[string]any{"available_at": "2026-01-01T00:00:00Z", "expires_at": exp}})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	grant("order:o1", 600000, expiry)
	grant("order:other", 1000, expiry)
	// 200 s were spent from the lot (a settlement allocation lowers remaining_ms).
	e.exec(`UPDATE live_credit_lots SET remaining_ms = remaining_ms - 200000 WHERE tenant_id=$1 AND grant_key='grant:order:o1'`, e.tenant)

	// An open session: refused, and NOTHING changes (no receipt, no revocation, no ledger entry).
	e.exec(`INSERT INTO live_credit_session_meters(tenant_id,business_session_id,runtime_session_id,generation) VALUES($1,'b1','r1','g1')`, e.tenant)
	if _, err := minuteClawbackErr(t, e, "order:o1", "refund:o1", now); !errors.Is(err, usecase.ErrTenantLiveSessionActive) {
		t.Fatalf("an open session must refuse the clawback: %v", err)
	}
	if rem, revoked := lotMS(t, e, "grant:order:o1"); rem != 400000 || revoked {
		t.Fatalf("a refused clawback must not touch the lot: %d %v", rem, revoked)
	}
	if countRows(t, e, `SELECT count(*) FROM clawback_receipts WHERE tenant_id=$1`, e.tenant) != 0 ||
		countRows(t, e, `SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id=$1 AND entry_kind='clawback'`, e.tenant) != 0 {
		t.Fatal("a refused clawback must leave no receipt and no ledger entry")
	}
	// A finalized meter that still needs settlement is unsettled accrual: still refused.
	e.exec(`UPDATE live_credit_session_meters SET finalized_at=now(), needs_settle=true WHERE tenant_id=$1`, e.tenant)
	if _, err := minuteClawbackErr(t, e, "order:o1", "refund:o1", now); !errors.Is(err, usecase.ErrTenantLiveSessionActive) {
		t.Fatalf("unsettled accrual must refuse the clawback: %v", err)
	}
	// Settled: the remainder is final and is taken.
	e.exec(`UPDATE live_credit_session_meters SET needs_settle=false WHERE tenant_id=$1`, e.tenant)
	otherBefore, _ := lotMS(t, e, "grant:order:other")
	first := minuteClawback(t, e, "order:o1", "refund:o1", now)
	if first.GrantedMS != 600000 || first.RecoveredMS != 400000 || !first.LotFound || first.Replayed {
		t.Fatalf("first clawback: %+v", first)
	}
	if rem, revoked := lotMS(t, e, "grant:order:o1"); rem != 0 || !revoked {
		t.Fatalf("lot must be emptied and revoked: %d %v", rem, revoked)
	}
	if after, revoked := lotMS(t, e, "grant:order:other"); after != otherBefore || revoked {
		t.Fatalf("another lot must be untouched: %d -> %d", otherBefore, after)
	}
	// Replays: the receipt answers, even once the tenant is live again, and nothing is written twice.
	e.exec(`INSERT INTO live_credit_session_meters(tenant_id,business_session_id,runtime_session_id,generation) VALUES($1,'b2','r2','g2')`, e.tenant)
	if again := minuteClawback(t, e, "order:o1", "refund:o1", now); again.RecoveredMS != 400000 || !again.Replayed || !again.LotFound {
		t.Fatalf("replay must return the stored result: %+v", again)
	}
	e.exec(`UPDATE live_credit_session_meters SET finalized_at=now() WHERE tenant_id=$1`, e.tenant)
	if countRows(t, e, `SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id=$1 AND entry_kind='clawback'`, e.tenant) != 1 {
		t.Fatal("exactly one clawback ledger entry expected")
	}
	// A new key on the revoked, empty lot recovers nothing and the zero result is a durable receipt.
	zero := minuteClawback(t, e, "order:o1", "refund:o1-b", now)
	if zero.RecoveredMS != 0 || zero.GrantedMS != 600000 || zero.Replayed {
		t.Fatalf("empty lot: %+v", zero)
	}
	if rep := minuteClawback(t, e, "order:o1", "refund:o1-b", now); rep.RecoveredMS != 0 || !rep.Replayed {
		t.Fatalf("zero-result replay: %+v", rep)
	}
	if missing := minuteClawback(t, e, "order:nope", "refund:nope", now); missing.LotFound || missing.RecoveredMS != 0 {
		t.Fatalf("unknown lot: %+v", missing)
	}
	if rep := minuteClawback(t, e, "order:nope", "refund:nope", now); !rep.Replayed || rep.LotFound {
		t.Fatalf("missing-lot replay: %+v", rep)
	}
	// The same request key for another grant is a conflict, never a silent answer.
	if _, err := minuteClawbackErr(t, e, "order:other", "refund:o1", now); !errors.Is(err, usecase.ErrLiveCreditConflict) {
		t.Fatalf("key reused for another grant: %v", err)
	}
	// An expired lot is reported as unrecovered, not recovered.
	grant("order:o2", 1000, "2026-02-01T00:00:00Z")
	if exp := minuteClawback(t, e, "order:o2", "refund:o2", now); exp.RecoveredMS != 0 || exp.GrantedMS != 1000 {
		t.Fatalf("expired lot: %+v", exp)
	}
	// Afterwards the balance is the other lot only: never negative, and a clawback is not usage.
	err := repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		s, err := tx.Summary(context.Background())
		if err == nil && (s.UsedMS != 0 || s.BalanceMS != otherBefore) {
			t.Errorf("used=%d balance=%d want 0/%d", s.UsedMS, s.BalanceMS, otherBefore)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A settlement correction returns minutes to the lots a session had used; a revoked lot is skipped, so it never turns spendable again.
func TestMinuteSettlementCorrectionNeverResurrectsARevokedLot(t *testing.T) {
	e := newNoticeEnv(t, "")
	now := time.Now().UTC().Truncate(time.Second) // DB now() is the wall clock; never pin a calendar date
	repo := NewPostgresLiveCreditRepository(e.pool)
	err := repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		_, err := tx.InsertEntry(context.Background(), e.tenant, usecase.LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: 600000, ReasonCode: "order", ActorID: "system",
			IdempotencyKey: "grant:order:r1", Basis: map[string]any{"available_at": "2026-01-01T00:00:00Z", "expires_at": now.Add(48 * time.Hour).Format(time.RFC3339)}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var lot string
	if err := e.pool.QueryRow(context.Background(), `SELECT id::text FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='grant:order:r1'`, e.tenant).Scan(&lot); err != nil {
		t.Fatal(err)
	}
	// A past session used 60 s of the lot, then the order was refunded (nothing open, lot emptied and revoked).
	e.exec(`UPDATE live_credit_lots SET remaining_ms=540000 WHERE id=$1::uuid`, lot)
	e.exec(`INSERT INTO live_credit_lot_sessions(tenant_id,business_session_id,runtime_session_id,generation,segment_tracking) VALUES($1,'b','r','g',true)`, e.tenant)
	e.exec(`INSERT INTO live_credit_lot_allocations(tenant_id,business_session_id,runtime_session_id,generation,lot_id,amount_ms) VALUES($1,'b','r','g',$2::uuid,60000)`, e.tenant, lot)
	e.exec(`INSERT INTO live_credit_lot_allocation_segments(tenant_id,business_session_id,runtime_session_id,generation,lot_id,start_at,end_at,amount_ms) VALUES($1,'b','r','g',$2::uuid,$3,$4,60000)`,
		e.tenant, lot, now, now.Add(time.Minute))
	if got := minuteClawback(t, e, "order:r1", "refund:r1", now); got.RecoveredMS != 540000 {
		t.Fatalf("clawback: %+v", got)
	}
	// Late evidence removes the session's billable time: every minute would go back to its lot.
	err = repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		return tx.(interface {
			SettleLots(context.Context, domain.LiveCreditIdentity, []domain.LiveCreditWindow) error
		}).SettleLots(context.Background(), domain.LiveCreditIdentity{TenantID: e.tenant, BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if rem, revoked := lotMS(t, e, "grant:order:r1"); rem != 0 || !revoked {
		t.Fatalf("a settlement correction must not restore a revoked lot: %d %v", rem, revoked)
	}
}

func TestWalletClawbackRevokesTheLotAndKeepsReceipts(t *testing.T) {
	if os.Getenv("LIVENTO_M5_TEST_DATABASE_URL") == "" {
		t.Skip("set LIVENTO_M5_TEST_DATABASE_URL")
	}
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "order:w1", 100, day(30))
	grantLot(t, w, e.tenant, "order:other", 40, day(60))
	// FEFO takes the 30 from the soonest-expiring lot (order:w1).
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 30, Key: "photo-1", Actor: "t", Reason: "photo"}); err != nil {
		t.Fatal(err)
	}
	if lotRemaining(t, e, e.tenant, "order:w1") != 70 {
		t.Fatal("fixture: 70 must remain")
	}
	first, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:w1", Key: "refund:w1", Actor: "op", Reason: "order refund"})
	if err != nil || first.Granted != 100 || first.Recovered != 70 || !first.LotFound || first.Replayed {
		t.Fatalf("clawback: %+v %v", first, err)
	}
	if lotRemaining(t, e, e.tenant, "order:w1") != 0 || lotRemaining(t, e, e.tenant, "order:other") != 40 {
		t.Fatal("the purchase lot is emptied, the other lot is untouched")
	}
	// The customer's earlier consumption is refunded afterwards: success, but nothing spendable comes back from the revoked lot.
	if replayed, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "photo-1", Amount: 30, Key: "photo-1-refund", Actor: "t", Reason: "failed render"}); err != nil || replayed {
		t.Fatalf("refund of the consumption: %v %v", replayed, err)
	}
	if lotRemaining(t, e, e.tenant, "order:w1") != 0 {
		t.Fatal("a revoked lot must not become spendable again")
	}
	s, err := w.Summary(ctx, e.tenant, usecase.UnitPhoto)
	if err != nil || s.Balance != 40 {
		t.Fatalf("spendable balance must be the other lot only: %+v %v", s, err)
	}
	var reason string
	if err := e.pool.QueryRow(ctx, `SELECT reason FROM unit_wallet_ledger WHERE tenant_id=$1 AND idempotency_key='photo-1-refund'`, e.tenant).Scan(&reason); err != nil || !strings.HasPrefix(reason, "revoked-not-restored:30 ") {
		t.Fatalf("the audit trail must say the credit was not restored: %q %v", reason, err)
	}
	// Repeating the completed order refund and the consumption refund are no-ops.
	if again, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:w1", Key: "refund:w1", Actor: "op", Reason: "order refund"}); err != nil || again.Recovered != 70 || !again.Replayed {
		t.Fatalf("replay: %+v %v", again, err)
	}
	if replayed, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "photo-1", Amount: 30, Key: "photo-1-refund", Actor: "t", Reason: "failed render"}); err != nil || !replayed {
		t.Fatalf("consumption refund replay: %v %v", replayed, err)
	}
	// A fully consumed lot recovers 0; the zero result is a durable receipt and replays unchanged after a later consumption reversal.
	grantLot(t, w, e.tenant, "order:w2", 50, day(10))
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 50, Key: "video-1", Actor: "t", Reason: "video"}); err != nil {
		t.Fatal(err)
	}
	zero, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:w2", Key: "refund:w2", Actor: "op", Reason: "order refund"})
	if err != nil || zero.Recovered != 0 || zero.Granted != 50 || !zero.LotFound || zero.Replayed {
		t.Fatalf("fully consumed lot: %+v %v", zero, err)
	}
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "video-1", Amount: 50, Key: "video-1-refund", Actor: "t", Reason: "failed"}); err != nil {
		t.Fatal(err)
	}
	if lotRemaining(t, e, e.tenant, "order:w2") != 0 {
		t.Fatal("the reversal must not resurrect the revoked lot")
	}
	if rep, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:w2", Key: "refund:w2", Actor: "op", Reason: "order refund"}); err != nil || rep.Recovered != 0 || !rep.Replayed || lotRemaining(t, e, e.tenant, "order:w2") != 0 {
		t.Fatalf("zero-result replay: %+v %v", rep, err)
	}
	none, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:ghost", Key: "refund:ghost", Actor: "op", Reason: "r"})
	if err != nil || none.LotFound || none.Recovered != 0 {
		t.Fatalf("unknown lot: %+v %v", none, err)
	}
	if rep, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:ghost", Key: "refund:ghost", Actor: "op", Reason: "r"}); err != nil || !rep.Replayed {
		t.Fatalf("missing-lot replay: %+v %v", rep, err)
	}
	if _, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:other", Key: "refund:w2", Actor: "op", Reason: "r"}); !errors.Is(err, usecase.ErrUnitWalletConflict) {
		t.Fatalf("key reused for another grant: %v", err)
	}
	if _, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: "bad", GrantKey: "x", Key: "k", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrUnitWalletInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}
