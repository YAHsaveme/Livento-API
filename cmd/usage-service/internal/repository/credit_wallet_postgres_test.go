package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// Credit wallet (migration 000100) on a real PostgreSQL: LIVENTO_M5_TEST_DATABASE_URL (superuser, seeds tenants and
// re-runs migration 000100). The wallet itself runs as a NOSUPERUSER NOBYPASSRLS non-owner login that, like the real
// usage-service role, only holds privileges on live_credit_lots; the migration must give it the wallet grants.

var walletT0 = time.Date(2026, 11, 8, 3, 0, 0, 0, time.UTC)

const walletRole = "g1_usage_role"

func walletEnv(t *testing.T) (*noticeEnv, *PostgresCreditWallet, *time.Time) {
	t.Helper()
	e := newNoticeEnv(t, "")
	ctx := context.Background()
	e.exec(`DO $r$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + walletRole + `') THEN
		CREATE ROLE ` + walletRole + ` LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'x'; END IF; END $r$`)
	e.exec(`GRANT USAGE ON SCHEMA public TO ` + walletRole)
	e.exec(`GRANT SELECT, INSERT, UPDATE ON live_credit_lots TO ` + walletRole)
	up, err := os.ReadFile("../../../../migrations/000100_credit_wallet.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(string(up)) // idempotent; mirrors the live_credit_lots ACL onto the wallet tables
	up104, err := os.ReadFile("../../../../migrations/000104_admin_entitlement_revocation.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(string(up104)) // idempotent; gives the same role the clawback receipts and the revoked_at columns
	fence, err := os.ReadFile("../../../../migrations/000109_credit_wallet_fences.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(string(fence)) // idempotent; the fence table and its grants
	u, err := url.Parse(os.Getenv("LIVENTO_M5_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(walletRole, "x")
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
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
	// available_at is part of the content when it is supplied explicitly; omitting it on a replay is fine.
	early := walletT0.Add(-time.Hour)
	g := usecase.CreditWalletGrant{TenantID: e.tenant, Amount: 5, Key: "order:av", Actor: "x", Reason: "x", AvailableAt: &early, ExpiresAt: day(30)}
	if _, err := w.Grant(ctx, g); err != nil {
		t.Fatal(err)
	}
	if replayed, err := w.Grant(ctx, g); err != nil || !replayed {
		t.Fatalf("same explicit availability replays: %v %v", replayed, err)
	}
	g.AvailableAt = nil
	if replayed, err := w.Grant(ctx, g); err != nil || !replayed {
		t.Fatalf("default availability on a replay is not compared: %v %v", replayed, err)
	}
	later := walletT0.Add(-30 * time.Minute)
	g.AvailableAt = &later
	if _, err := w.Grant(ctx, g); !errors.Is(err, usecase.ErrCreditWalletConflict) {
		t.Fatalf("another explicit availability must conflict: %v", err)
	}
	grantLot(t, w, e.tenant, "order:def", 5, day(30)) // stored with the default availability (now)
	g2 := usecase.CreditWalletGrant{TenantID: e.tenant, Amount: 5, Key: "order:def", Actor: "x", Reason: "x", AvailableAt: &early, ExpiresAt: day(30)}
	if _, err := w.Grant(ctx, g2); !errors.Is(err, usecase.ErrCreditWalletConflict) {
		t.Fatalf("explicit availability differing from the stored default must conflict: %v", err)
	}
	s, err := w.Summary(ctx, e.tenant)
	if err != nil || s.Balance != 120 || len(s.Lots) != 3 || s.NearestExpiresAt == nil || !s.NearestExpiresAt.Equal(*day(30)) {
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
	// Without a tenant context the policy either hides every row or refuses the query (invalid uuid): never any data.
	var n int
	err := w.db.QueryRow(ctx, `SELECT count(*) FROM credit_wallet_lots`).Scan(&n)
	var pgErr *pgconn.PgError
	if err == nil && n != 0 || err != nil && !(errors.As(err, &pgErr) && (pgErr.Code == "22P02" || pgErr.Code == "42501")) {
		t.Fatalf("RLS: want no rows or an invalid-tenant refusal, got n=%d err=%v", n, err)
	}
	// The role got only what the live minute wallet role has: no UPDATE/DELETE on the append-only ledger.
	var canEdit bool
	if err := e.pool.QueryRow(ctx, `SELECT has_table_privilege($1, 'credit_wallet_ledger', 'UPDATE') OR has_table_privilege($1, 'credit_wallet_ledger', 'DELETE')`, walletRole).Scan(&canEdit); err != nil || canEdit {
		t.Fatalf("ledger edit privilege: %v %v", canEdit, err)
	}
}

func TestCreditWalletAdminViewListsLotsWithSourceAndNewestLedgerFirst(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "order:v1", 110, day(30))
	grantLot(t, w, e.tenant, "admin:v2", 20, nil)
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 15, Key: "use:1", Actor: "t", Reason: "t"}); err != nil {
		t.Fatal(err)
	}
	v, err := w.AdminView(ctx, e.tenant, 2)
	if err != nil || len(v.Lots) != 2 || len(v.Ledger) != 2 {
		t.Fatalf("view: %+v %v", v, err)
	}
	src := map[string]int64{}
	for _, l := range v.Lots {
		src[l.SourceKey] = l.Remaining
	}
	if src["order:v1"] != 95 || src["admin:v2"] != 20 {
		t.Fatalf("FEFO consumed the expiring lot first: %+v", src)
	}
	if v.Ledger[0].Kind != "consume" || v.Ledger[0].Key != "use:1" || v.Ledger[1].Kind != "grant" {
		t.Fatalf("ledger newest first: %+v", v.Ledger)
	}
	if _, err := w.AdminView(ctx, "nope", 1); !errors.Is(err, usecase.ErrCreditWalletInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}

func TestCreditWalletAdminViewTotalsCoverEveryLot(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	for i := 0; i < 103; i++ {
		grantLot(t, w, e.tenant, "bulk:"+uuid.NewString(), 1, day(10+i%3))
	}
	v, err := w.AdminView(ctx, e.tenant, 1)
	if err != nil || len(v.Lots) != 100 || v.Balance != 103 || v.NearestExpiresAt == nil || !v.NearestExpiresAt.Equal(*day(10)) {
		t.Fatalf("totals over all 103 lots while the list is capped at 100: %d lots, %+v %v", len(v.Lots), v, err)
	}
}

// A refund of a consumption that does not exist leaves a fence; the late consume with that key is then rejected, a replay of
// a real consumption still works, and refunding a real consumption fences nothing.
func TestCreditWalletRefundOfAMissingConsumptionFencesALateConsume(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	refund := func(consumeKey, key string) error {
		_, err := w.Refund(ctx, usecase.CreditWalletRefund{TenantID: e.tenant, ConsumeKey: consumeKey, Amount: 5, Key: key, Actor: "a", Reason: "closed", FenceIfMissing: true})
		return err
	}
	consume := func(key string) error {
		_, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 5, Key: key, Actor: "a", Reason: "order"})
		return err
	}
	if err := refund("late", "r-late"); !errors.Is(err, usecase.ErrCreditWalletNotFound) {
		t.Fatalf("a missing consumption is still reported as not found: %v", err)
	}
	if err := consume("late"); !errors.Is(err, usecase.ErrCreditWalletFenced) {
		t.Fatalf("the late consume must be fenced: %v", err)
	}
	if lotRemaining(t, e, e.tenant, "A") != 50 {
		t.Fatal("a fenced consume charges nothing")
	}
	// The fence is durable and idempotent.
	if err := refund("late", "r-late2"); !errors.Is(err, usecase.ErrCreditWalletNotFound) {
		t.Fatal(err)
	}
	// A real consumption: replay works, refunding it fences nothing, and its key can be replayed afterwards.
	if err := consume("real"); err != nil {
		t.Fatal(err)
	}
	if err := refund("real", "r-real"); err != nil {
		t.Fatal(err)
	}
	if err := consume("real"); err != nil {
		t.Fatalf("replay of an existing consumption must keep working: %v", err)
	}
	// Another tenant's keys are not fenced by ours.
	other := uuid.NewString()
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'O', $2, $3)`, other, "o-"+other, e.owner)
	grantLot(t, w, other, "B", 50, day(10))
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: other, Amount: 5, Key: "late", Actor: "a", Reason: "order"}); err != nil {
		t.Fatalf("a fence is per tenant: %v", err)
	}
}

// The generic refund (platform-admin refunds, any other caller) keeps its old behaviour: not found, NO side effect. Only a
// refund that asks for it (fence_if_missing) fences, and repeating it under another refund key still leaves one fence.
func TestCreditWalletGenericRefundOfAnUnknownKeyLeavesNoFence(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	generic := usecase.CreditWalletRefund{TenantID: e.tenant, ConsumeKey: "admin-key", Amount: 5, Key: "g1", Actor: "a", Reason: "admin"}
	if _, err := w.Refund(ctx, generic); !errors.Is(err, usecase.ErrCreditWalletNotFound) {
		t.Fatalf("unknown key: %v", err)
	}
	var fences int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM credit_wallet_fences WHERE tenant_id=$1`, e.tenant).Scan(&fences)
	if fences != 0 {
		t.Fatalf("a generic refund must not fence: %d", fences)
	}
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 5, Key: "admin-key", Actor: "a", Reason: "later"}); err != nil {
		t.Fatalf("a later consume of the key must succeed: %v", err)
	}
	fenced := usecase.CreditWalletRefund{TenantID: e.tenant, ConsumeKey: "closed-key", Amount: 5, Key: "f1", Actor: "a", Reason: "x", FenceIfMissing: true}
	if _, err := w.Refund(ctx, fenced); !errors.Is(err, usecase.ErrCreditWalletNotFound) {
		t.Fatal(err)
	}
	fenced.Key, fenced.Amount = "f2", 9 // another refund key and payload for the same missing consumption
	if _, err := w.Refund(ctx, fenced); !errors.Is(err, usecase.ErrCreditWalletNotFound) {
		t.Fatal(err)
	}
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM credit_wallet_fences WHERE tenant_id=$1 AND consume_key='closed-key'`, e.tenant).Scan(&fences)
	if fences != 1 {
		t.Fatalf("fences are deduplicated by consumption key: %d", fences)
	}
	if _, err := w.Consume(ctx, usecase.CreditWalletConsume{TenantID: e.tenant, Amount: 5, Key: "closed-key", Actor: "a", Reason: "late"}); !errors.Is(err, usecase.ErrCreditWalletFenced) {
		t.Fatalf("fence_if_missing must fence: %v", err)
	}
}
