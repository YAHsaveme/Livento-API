package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// Order-refund clawbacks (migration 000104) on a real PostgreSQL (LIVENTO_M5_TEST_DATABASE_URL, like the wallet suite).

func minuteClawback(t *testing.T, e *noticeEnv, grantKey, request string, now time.Time) usecase.ClawbackResult {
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
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMinuteClawbackTakesOnlyTheUnspentRemainderAndIsIdempotent(t *testing.T) {
	e := newNoticeEnv(t, "")
	now := time.Date(2026, 11, 8, 3, 0, 0, 0, time.UTC)
	expiry := now.Add(24 * time.Hour).Format(time.RFC3339)
	repo := NewPostgresLiveCreditRepository(e.pool)
	err := repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		_, err := tx.InsertEntry(context.Background(), e.tenant, usecase.LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: 600000, ReasonCode: "order", ActorID: "system",
			IdempotencyKey: "grant:order:o1", Basis: map[string]any{"available_at": "2026-01-01T00:00:00Z", "expires_at": expiry}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// 200 s were spent from the lot (a settlement allocation lowers remaining_ms).
	e.exec(`UPDATE live_credit_lots SET remaining_ms = remaining_ms - 200000 WHERE tenant_id=$1 AND grant_key='grant:order:o1'`, e.tenant)
	first := minuteClawback(t, e, "order:o1", "refund:o1", now)
	if first.GrantedMS != 600000 || first.RecoveredMS != 400000 || !first.LotFound || first.Replayed {
		t.Fatalf("first clawback: %+v", first)
	}
	again := minuteClawback(t, e, "order:o1", "refund:o1", now)
	if again.RecoveredMS != 400000 || !again.Replayed {
		t.Fatalf("replay must return the stored result: %+v", again)
	}
	var remaining, entries int64
	if err := e.pool.QueryRow(context.Background(), `SELECT remaining_ms FROM live_credit_lots WHERE tenant_id=$1 AND grant_key='grant:order:o1'`, e.tenant).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining %d %v", remaining, err)
	}
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id=$1 AND entry_kind='clawback'`, e.tenant).Scan(&entries); err != nil || entries != 1 {
		t.Fatalf("exactly one clawback entry expected, got %d %v", entries, err)
	}
	// A second request on a fully spent lot recovers nothing and never goes negative.
	if zero := minuteClawback(t, e, "order:o1", "refund:o1-b", now); zero.RecoveredMS != 0 || zero.GrantedMS != 600000 {
		t.Fatalf("spent lot: %+v", zero)
	}
	if missing := minuteClawback(t, e, "order:nope", "refund:nope", now); missing.LotFound || missing.RecoveredMS != 0 {
		t.Fatalf("unknown lot: %+v", missing)
	}
	// An expired lot is reported as unrecovered, not recovered.
	err = repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		_, err := tx.InsertEntry(context.Background(), e.tenant, usecase.LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: 1000, ReasonCode: "order", ActorID: "system",
			IdempotencyKey: "grant:order:o2", Basis: map[string]any{"available_at": "2026-01-01T00:00:00Z", "expires_at": "2026-02-01T00:00:00Z"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if exp := minuteClawback(t, e, "order:o2", "refund:o2", now); exp.RecoveredMS != 0 || exp.GrantedMS != 1000 {
		t.Fatalf("expired lot: %+v", exp)
	}
	// A clawback is not usage: the "used" figure of the summary ignores it.
	err = repo.InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		s, err := tx.Summary(context.Background())
		if err == nil && s.UsedMS != 0 {
			t.Errorf("clawback must not count as used minutes, got %d", s.UsedMS)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWalletClawbackTakesOnlyTheUnspentRemainderAndIsIdempotent(t *testing.T) {
	if os.Getenv("LIVENTO_M5_TEST_DATABASE_URL") == "" {
		t.Skip("set LIVENTO_M5_TEST_DATABASE_URL")
	}
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "order:w1", 100, day(30))
	grantLot(t, w, e.tenant, "order:other", 40, day(30))
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 30, Key: "photo-1", Actor: "t", Reason: "photo"}); err != nil {
		t.Fatal(err)
	}
	// FEFO took 30 from one of the lots; whichever it was, the clawback only takes what remains of order:w1.
	left := lotRemaining(t, e, e.tenant, "order:w1")
	first, err := w.Clawback(ctx, usecase.CreditWalletClawback{TenantID: e.tenant, GrantKey: "order:w1", Key: "refund:w1", Actor: "op", Reason: "order refund"})
	if err != nil || first.Granted != 100 || first.Recovered != left || !first.LotFound || first.Replayed {
		t.Fatalf("clawback: %+v %v (left %d)", first, err, left)
	}
	if lotRemaining(t, e, e.tenant, "order:w1") != 0 {
		t.Fatal("the lot must be emptied")
	}
	again, err := w.Clawback(ctx, usecase.CreditWalletClawback{TenantID: e.tenant, GrantKey: "order:w1", Key: "refund:w1", Actor: "op", Reason: "order refund"})
	if err != nil || again.Recovered != first.Recovered || (left > 0 && !again.Replayed) {
		t.Fatalf("replay: %+v %v", again, err)
	}
	if lotRemaining(t, e, e.tenant, "order:other") < 0 {
		t.Fatal("another lot must be untouched")
	}
	none, err := w.Clawback(ctx, usecase.CreditWalletClawback{TenantID: e.tenant, GrantKey: "order:ghost", Key: "refund:ghost", Actor: "op", Reason: "r"})
	if err != nil || none.LotFound || none.Recovered != 0 {
		t.Fatalf("unknown lot: %+v %v", none, err)
	}
	if _, err := w.Clawback(ctx, usecase.CreditWalletClawback{TenantID: "bad", GrantKey: "x", Key: "k", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrCreditWalletInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}
