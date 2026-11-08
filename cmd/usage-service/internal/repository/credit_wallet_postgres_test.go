package repository

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// Credit wallet (migration 000100) on a real PostgreSQL: LIVENTO_M5_TEST_DATABASE_URL (superuser, seeds tenants).
// LIVENTO_G1_TEST_APP_DATABASE_URL (a NOSUPERUSER NOBYPASSRLS role with DML on the wallet tables) is optional
// and, when set, runs the wallet itself under RLS.

var walletT0 = time.Date(2026, 11, 8, 3, 0, 0, 0, time.UTC)

func walletEnv(t *testing.T) (*noticeEnv, *PostgresCreditWallet, *time.Time) {
	t.Helper()
	e := newNoticeEnv(t, "")
	pool := e.pool
	if url := os.Getenv("LIVENTO_G1_TEST_APP_DATABASE_URL"); url != "" {
		var err error
		if pool, err = pgxpool.New(context.Background(), url); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
	}
	now := walletT0
	w := NewPostgresCreditWallet(pool)
	w.now = func() time.Time { return now }
	return e, w, &now
}

func day(n int) *time.Time { v := walletT0.Add(time.Duration(n) * 24 * time.Hour); return &v }

func grantLot(t *testing.T, w *PostgresCreditWallet, tenant, key string, amount int64, expires *time.Time) {
	t.Helper()
	if replayed, err := w.Grant(context.Background(), usecase.CreditWalletGrant{TenantID: tenant, Amount: amount, Key: key, Actor: "test", Reason: "test", ExpiresAt: expires}); err != nil || replayed {
		t.Fatalf("grant %s: %v %v", key, replayed, err)
	}
}

func lotRemaining(t *testing.T, e *noticeEnv, tenant, key string) int64 {
	t.Helper()
	var n int64
	if err := e.pool.QueryRow(context.Background(), `SELECT remaining FROM credit_wallet_lots WHERE tenant_id=$1 AND grant_key=$2`, tenant, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreditWalletGrantIsIdempotentAndConflictsOnDifferentContent(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "order:1", 110, day(30))
	if replayed, err := w.Grant(ctx, usecase.CreditWalletGrant{TenantID: e.tenant, Amount: 110, Key: "order:1", Actor: "x", Reason: "x", ExpiresAt: day(30)}); err != nil || !replayed {
		t.Fatalf("replay: %v %v", replayed, err)
	}
	for _, bad := range []usecase.CreditWalletGrant{
		{TenantID: e.tenant, Amount: 111, Key: "order:1", Actor: "x", Reason: "x", ExpiresAt: day(30)},
		{TenantID: e.tenant, Amount: 110, Key: "order:1", Actor: "x", Reason: "x", ExpiresAt: day(31)},
	} {
		if _, err := w.Grant(ctx, bad); !errors.Is(err, usecase.ErrCreditWalletConflict) {
			t.Fatalf("changed content must conflict: %v", err)
		}
	}
	s, err := w.Summary(ctx, e.tenant)
	if err != nil || s.Balance != 110 || len(s.Lots) != 1 || s.NearestExpiresAt == nil || !s.NearestExpiresAt.Equal(*day(30)) {
		t.Fatalf("summary: %+v %v", s, err)
	}
	if _, err := w.Grant(ctx, usecase.CreditWalletGrant{TenantID: "nope", Amount: 1, Key: "k", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrCreditWalletInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}

func TestCreditWalletConsumesOldestExpiryFirstAcrossLotsAtomically(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	grantLot(t, w, e.tenant, "B", 30, day(5))
	grantLot(t, w, e.tenant, "C", 20, nil) // never expires: spent last
	consume := func(key string, n int64) (bool, error) {
		return w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: n, Key: key, Actor: "test", Reason: "photo"})
	}
	if _, err := consume("too-much", 101); !errors.Is(err, usecase.ErrCreditWalletInsufficient) {
		t.Fatalf("insufficient: %v", err)
	}
	if lotRemaining(t, e, e.tenant, "A") != 50 || lotRemaining(t, e, e.tenant, "B") != 30 || lotRemaining(t, e, e.tenant, "C") != 20 {
		t.Fatal("a failed consumption must change nothing")
	}
	if replayed, err := consume("c1", 60); err != nil || replayed {
		t.Fatalf("consume: %v %v", replayed, err)
	}
	if a, b, c := lotRemaining(t, e, e.tenant, "A"), lotRemaining(t, e, e.tenant, "B"), lotRemaining(t, e, e.tenant, "C"); a != 20 || b != 0 || c != 20 {
		t.Fatalf("FEFO: A=%d B=%d C=%d", a, b, c)
	}
	if replayed, err := consume("c1", 60); err != nil || !replayed {
		t.Fatalf("replay: %v %v", replayed, err)
	}
	if _, err := consume("c1", 61); !errors.Is(err, usecase.ErrCreditWalletConflict) {
		t.Fatalf("same key, other amount: %v", err)
	}
	if s, _ := w.Summary(ctx, e.tenant); s.Balance != 40 {
		t.Fatalf("balance after one consumption (replay must not take twice): %d", s.Balance)
	}
}

func TestCreditWalletIgnoresExpiredAndFutureLots(t *testing.T) {
	e, w, now := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "short", 40, day(1))
	grantLot(t, w, e.tenant, "long", 10, day(30))
	future := day(2)
	if _, err := w.Grant(ctx, usecase.CreditWalletGrant{TenantID: e.tenant, Amount: 99, Key: "later", Actor: "a", Reason: "r", AvailableAt: future, ExpiresAt: day(40)}); err != nil {
		t.Fatal(err)
	}
	*now = walletT0.Add(36 * time.Hour) // "short" expired, "later" not yet available
	if s, _ := w.Summary(ctx, e.tenant); s.Balance != 10 {
		t.Fatalf("only the live lot counts: %+v", s)
	}
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 11, Key: "k", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrCreditWalletInsufficient) {
		t.Fatalf("expired credit is not spendable: %v", err)
	}
}

func TestCreditWalletRefundReturnsToTheOriginalLotsIdempotently(t *testing.T) {
	e, w, now := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	grantLot(t, w, e.tenant, "B", 30, day(5))
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 40, Key: "job", Actor: "a", Reason: "video"}); err != nil {
		t.Fatal(err) // B 30 + A 10
	}
	refund := func(key string, n int64) (bool, error) {
		return w.Refund(ctx, usecase.CreditWalletRefund{TenantID: e.tenant, ConsumeKey: "job", Amount: n, Key: key, Actor: "a", Reason: "failed"})
	}
	if replayed, err := refund("r1", 35); err != nil || replayed {
		t.Fatalf("refund: %v %v", replayed, err)
	}
	if b, a := lotRemaining(t, e, e.tenant, "B"), lotRemaining(t, e, e.tenant, "A"); b != 30 || a != 45 {
		t.Fatalf("restored to the original lots: B=%d A=%d", b, a)
	}
	if replayed, err := refund("r1", 35); err != nil || !replayed {
		t.Fatalf("replay: %v %v", replayed, err)
	}
	if _, err := refund("r2", 6); !errors.Is(err, usecase.ErrCreditWalletNotRefundable) {
		t.Fatalf("only 5 left to return: %v", err)
	}
	if _, err := w.Refund(ctx, usecase.CreditWalletRefund{TenantID: e.tenant, ConsumeKey: "ghost", Amount: 1, Key: "r3", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrCreditWalletNotFound) {
		t.Fatalf("unknown consumption: %v", err)
	}
	if _, err := refund("r1", 36); !errors.Is(err, usecase.ErrCreditWalletConflict) {
		t.Fatalf("same key other amount: %v", err)
	}
	// A refund into a lot that has expired meanwhile restores the lot but is not spendable.
	*now = walletT0.Add(6 * 24 * time.Hour)
	if replayed, err := refund("r4", 5); err != nil || replayed {
		t.Fatalf("late refund: %v %v", replayed, err)
	}
	if s, _ := w.Summary(ctx, e.tenant); s.Balance != 50 || len(s.Lots) != 1 {
		t.Fatalf("expired lot stays unspendable: %+v", s)
	}
}

func TestCreditWalletConcurrentConsumptionsNeverOverspendAndReplayOnce(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 60, day(10))
	grantLot(t, w, e.tenant, "B", 40, day(5))
	var ok, insufficient atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 10, Key: "k" + uuid.NewString(), Actor: "a", Reason: "r"})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, usecase.ErrCreditWalletInsufficient):
				insufficient.Add(1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 10 || insufficient.Load() != 10 {
		t.Fatalf("ok=%d insufficient=%d", ok.Load(), insufficient.Load())
	}
	if s, _ := w.Summary(ctx, e.tenant); s.Balance != 0 {
		t.Fatalf("balance %d", s.Balance)
	}

	other := newTenant(t, e)
	grantLot(t, w, other, "A", 100, nil)
	var applied atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replayed, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: other, Amount: 7, Key: "same", Actor: "a", Reason: "r"})
			if err != nil {
				t.Errorf("same key: %v", err)
			} else if !replayed {
				applied.Add(1)
			}
		}()
	}
	wg.Wait()
	if s, _ := w.Summary(ctx, other); applied.Load() != 1 || s.Balance != 93 {
		t.Fatalf("one key applies once: applied=%d balance=%d", applied.Load(), s.Balance)
	}
}

func newTenant(t *testing.T, e *noticeEnv) string {
	t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T2', $2, $3)`, id, "t-"+id, e.owner)
	return id
}

func TestCreditWalletLedgerIsAppendOnlyAndTenantsAreIsolated(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 10, nil)
	if _, err := e.pool.Exec(ctx, `UPDATE credit_wallet_ledger SET amount = 99 WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("ledger must be append-only")
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM credit_wallet_ledger WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("ledger must be append-only")
	}
	other := newTenant(t, e)
	if s, err := w.Summary(ctx, other); err != nil || s.Balance != 0 {
		t.Fatalf("another tenant sees nothing: %+v %v", s, err)
	}
	if os.Getenv("LIVENTO_G1_TEST_APP_DATABASE_URL") != "" {
		var n int
		// Without a tenant context the policy either hides every row or refuses the query: never any data.
		if err := w.db.QueryRow(ctx, `SELECT count(*) FROM credit_wallet_lots`).Scan(&n); err == nil && n != 0 {
			t.Fatalf("RLS: a connection without tenant context sees %d lots", n)
		}
	}
}
