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

// Unit wallet (migrations 000100 + 000110) on a real PostgreSQL: LIVENTO_M5_TEST_DATABASE_URL (superuser, fully migrated, seeds tenants). The wallet itself runs as a NOSUPERUSER NOBYPASSRLS non-owner login that, like the real
// usage-service role, only holds privileges on live_credit_lots; the migration must give it the wallet grants.

var walletT0 = time.Now().UTC().Truncate(time.Second) // DB now() is the wall clock; never pin a calendar date

const walletRole = "g1_usage_role"

func walletEnv(t *testing.T) (*noticeEnv, *PostgresUnitWallet, *time.Time) {
	t.Helper()
	e := newNoticeEnv(t, "")
	ctx := context.Background()
	e.exec(`DO $r$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + walletRole + `') THEN
		CREATE ROLE ` + walletRole + ` LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'x'; END IF; END $r$`)
	e.exec(`GRANT USAGE ON SCHEMA public TO ` + walletRole)
	e.exec(`GRANT SELECT, INSERT, UPDATE ON live_credit_lots TO ` + walletRole)
	// Migrations 000100/000104/000109/000110 mirror the live_credit_lots ACL onto the wallet tables only for logins that existed
	// when they ran; this role is created now, so it gets the same grants the migrations give the real usage-service login.
	e.exec(`GRANT SELECT, INSERT, UPDATE ON unit_wallet_lots, unit_wallet_allocations TO ` + walletRole)
	e.exec(`GRANT SELECT, INSERT ON unit_wallet_ledger, unit_wallet_fences, clawback_receipts TO ` + walletRole)
	e.exec(`GRANT USAGE ON SEQUENCE unit_wallet_ledger_id_seq TO ` + walletRole)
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
	w := NewPostgresUnitWallet(pool)
	w.now = func() time.Time { return now }
	return e, w, &now
}

func day(n int) *time.Time { v := walletT0.Add(time.Duration(n) * 24 * time.Hour); return &v }

func grantLot(t *testing.T, w *PostgresUnitWallet, tenant, key string, amount int64, expires *time.Time) {
	t.Helper()
	if replayed, err := w.Grant(context.Background(), usecase.UnitWalletGrant{Kind: usecase.UnitPhoto, TenantID: tenant, Amount: amount, Key: key, Actor: "test", Reason: "test", ExpiresAt: expires}); err != nil || replayed {
		t.Fatalf("grant %s: %v %v", key, replayed, err)
	}
}

func lotRemaining(t *testing.T, e *noticeEnv, tenant, key string) int64 {
	t.Helper()
	var n int64
	if err := e.pool.QueryRow(context.Background(), `SELECT remaining FROM unit_wallet_lots WHERE tenant_id=$1 AND grant_key=$2`, tenant, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUnitWalletGrantIsIdempotentAndConflictsOnDifferentContent(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "order:1", 110, day(30))
	if replayed, err := w.Grant(ctx, usecase.UnitWalletGrant{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 110, Key: "order:1", Actor: "x", Reason: "x", ExpiresAt: day(30)}); err != nil || !replayed {
		t.Fatalf("replay: %v %v", replayed, err)
	}
	for _, bad := range []usecase.UnitWalletGrant{
		{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 111, Key: "order:1", Actor: "x", Reason: "x", ExpiresAt: day(30)},
		{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 110, Key: "order:1", Actor: "x", Reason: "x", ExpiresAt: day(31)},
	} {
		if _, err := w.Grant(ctx, bad); !errors.Is(err, usecase.ErrUnitWalletConflict) {
			t.Fatalf("changed content must conflict: %v", err)
		}
	}
	// available_at is part of the content when it is supplied explicitly; omitting it on a replay is fine.
	early := walletT0.Add(-time.Hour)
	g := usecase.UnitWalletGrant{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 5, Key: "order:av", Actor: "x", Reason: "x", AvailableAt: &early, ExpiresAt: day(30)}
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
	if _, err := w.Grant(ctx, g); !errors.Is(err, usecase.ErrUnitWalletConflict) {
		t.Fatalf("another explicit availability must conflict: %v", err)
	}
	grantLot(t, w, e.tenant, "order:def", 5, day(30)) // stored with the default availability (now)
	g2 := usecase.UnitWalletGrant{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 5, Key: "order:def", Actor: "x", Reason: "x", AvailableAt: &early, ExpiresAt: day(30)}
	if _, err := w.Grant(ctx, g2); !errors.Is(err, usecase.ErrUnitWalletConflict) {
		t.Fatalf("explicit availability differing from the stored default must conflict: %v", err)
	}
	s, err := w.Summary(ctx, e.tenant, usecase.UnitPhoto)
	if err != nil || s.Balance != 120 || len(s.Lots) != 3 || s.NearestExpiresAt == nil || !s.NearestExpiresAt.Equal(*day(30)) {
		t.Fatalf("summary: %+v %v", s, err)
	}
	if _, err := w.Grant(ctx, usecase.UnitWalletGrant{Kind: usecase.UnitPhoto, TenantID: "nope", Amount: 1, Key: "k", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrUnitWalletInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}

func TestUnitWalletConsumesOldestExpiryFirstAcrossLotsAtomically(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	grantLot(t, w, e.tenant, "B", 30, day(5))
	grantLot(t, w, e.tenant, "C", 20, nil) // never expires: spent last
	consume := func(key string, n int64) (bool, error) {
		return w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: n, Key: key, Actor: "test", Reason: "photo"})
	}
	if _, err := consume("too-much", 101); !errors.Is(err, usecase.ErrUnitWalletInsufficient) {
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
	if _, err := consume("c1", 61); !errors.Is(err, usecase.ErrUnitWalletConflict) {
		t.Fatalf("same key, other amount: %v", err)
	}
	if s, _ := w.Summary(ctx, e.tenant, usecase.UnitPhoto); s.Balance != 40 {
		t.Fatalf("balance after one consumption (replay must not take twice): %d", s.Balance)
	}
}

func TestUnitWalletIgnoresExpiredAndFutureLots(t *testing.T) {
	e, w, now := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "short", 40, day(1))
	grantLot(t, w, e.tenant, "long", 10, day(30))
	future := day(2)
	if _, err := w.Grant(ctx, usecase.UnitWalletGrant{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 99, Key: "later", Actor: "a", Reason: "r", AvailableAt: future, ExpiresAt: day(40)}); err != nil {
		t.Fatal(err)
	}
	*now = walletT0.Add(36 * time.Hour) // "short" expired, "later" not yet available
	if s, _ := w.Summary(ctx, e.tenant, usecase.UnitPhoto); s.Balance != 10 {
		t.Fatalf("only the live lot counts: %+v", s)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 11, Key: "k", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrUnitWalletInsufficient) {
		t.Fatalf("expired credit is not spendable: %v", err)
	}
}

func TestUnitWalletRefundReturnsToTheOriginalLotsIdempotently(t *testing.T) {
	e, w, now := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	grantLot(t, w, e.tenant, "B", 30, day(5))
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 40, Key: "job", Actor: "a", Reason: "video"}); err != nil {
		t.Fatal(err) // B 30 + A 10
	}
	refund := func(key string, n int64) (bool, error) {
		return w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "job", Amount: n, Key: key, Actor: "a", Reason: "failed"})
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
	if _, err := refund("r2", 6); !errors.Is(err, usecase.ErrUnitWalletNotRefundable) {
		t.Fatalf("only 5 left to return: %v", err)
	}
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "ghost", Amount: 1, Key: "r3", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatalf("unknown consumption: %v", err)
	}
	if _, err := refund("r1", 36); !errors.Is(err, usecase.ErrUnitWalletConflict) {
		t.Fatalf("same key other amount: %v", err)
	}
	// A refund into a lot that has expired meanwhile restores the lot but is not spendable.
	*now = walletT0.Add(6 * 24 * time.Hour)
	if replayed, err := refund("r4", 5); err != nil || replayed {
		t.Fatalf("late refund: %v %v", replayed, err)
	}
	if s, _ := w.Summary(ctx, e.tenant, usecase.UnitPhoto); s.Balance != 50 || len(s.Lots) != 1 {
		t.Fatalf("expired lot stays unspendable: %+v", s)
	}
}

func TestUnitWalletConcurrentConsumptionsNeverOverspendAndReplayOnce(t *testing.T) {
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
			_, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 10, Key: "k" + uuid.NewString(), Actor: "a", Reason: "r"})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, usecase.ErrUnitWalletInsufficient):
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
	if s, _ := w.Summary(ctx, e.tenant, usecase.UnitPhoto); s.Balance != 0 {
		t.Fatalf("balance %d", s.Balance)
	}

	other := newTenant(t, e)
	grantLot(t, w, other, "A", 100, nil)
	var applied atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replayed, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: other, Amount: 7, Key: "same", Actor: "a", Reason: "r"})
			if err != nil {
				t.Errorf("same key: %v", err)
			} else if !replayed {
				applied.Add(1)
			}
		}()
	}
	wg.Wait()
	if s, _ := w.Summary(ctx, other, usecase.UnitPhoto); applied.Load() != 1 || s.Balance != 93 {
		t.Fatalf("one key applies once: applied=%d balance=%d", applied.Load(), s.Balance)
	}
}

func newTenant(t *testing.T, e *noticeEnv) string {
	t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T2', $2, $3)`, id, "t-"+id, e.owner)
	return id
}

func TestUnitWalletLedgerIsAppendOnlyAndTenantsAreIsolated(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 10, nil)
	if _, err := e.pool.Exec(ctx, `UPDATE unit_wallet_ledger SET amount = 99 WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("ledger must be append-only")
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM unit_wallet_ledger WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("ledger must be append-only")
	}
	other := newTenant(t, e)
	if s, err := w.Summary(ctx, other, usecase.UnitPhoto); err != nil || s.Balance != 0 {
		t.Fatalf("another tenant sees nothing: %+v %v", s, err)
	}
	// Without a tenant context the policy either hides every row or refuses the query (invalid uuid): never any data.
	var n int
	err := w.db.QueryRow(ctx, `SELECT count(*) FROM unit_wallet_lots`).Scan(&n)
	var pgErr *pgconn.PgError
	if err == nil && n != 0 || err != nil && !(errors.As(err, &pgErr) && (pgErr.Code == "22P02" || pgErr.Code == "42501")) {
		t.Fatalf("RLS: want no rows or an invalid-tenant refusal, got n=%d err=%v", n, err)
	}
	// The role got only what the live minute wallet role has: no UPDATE/DELETE on the append-only ledger.
	var canEdit bool
	if err := e.pool.QueryRow(ctx, `SELECT has_table_privilege($1, 'unit_wallet_ledger', 'UPDATE') OR has_table_privilege($1, 'unit_wallet_ledger', 'DELETE')`, walletRole).Scan(&canEdit); err != nil || canEdit {
		t.Fatalf("ledger edit privilege: %v %v", canEdit, err)
	}
}

func TestUnitWalletAdminViewListsLotsWithSourceAndNewestLedgerFirst(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "order:v1", 110, day(30))
	grantLot(t, w, e.tenant, "admin:v2", 20, nil)
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 15, Key: "use:1", Actor: "t", Reason: "t"}); err != nil {
		t.Fatal(err)
	}
	v, err := w.AdminView(ctx, e.tenant, usecase.UnitPhoto, 2)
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
	if _, err := w.AdminView(ctx, "nope", usecase.UnitPhoto, 1); !errors.Is(err, usecase.ErrUnitWalletInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}

func TestUnitWalletAdminViewTotalsCoverEveryLot(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	for i := 0; i < 103; i++ {
		grantLot(t, w, e.tenant, "bulk:"+uuid.NewString(), 1, day(10+i%3))
	}
	v, err := w.AdminView(ctx, e.tenant, usecase.UnitPhoto, 1)
	if err != nil || len(v.Lots) != 100 || v.Balance != 103 || v.NearestExpiresAt == nil || !v.NearestExpiresAt.Equal(*day(10)) {
		t.Fatalf("totals over all 103 lots while the list is capped at 100: %d lots, %+v %v", len(v.Lots), v, err)
	}
}

// A refund of a consumption that does not exist leaves a fence; the late consume with that key is then rejected, a replay of
// a real consumption still works, and refunding a real consumption fences nothing.
func TestUnitWalletRefundOfAMissingConsumptionFencesALateConsume(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	refund := func(consumeKey, key string) error {
		_, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: consumeKey, Amount: 5, Key: key, Actor: "a", Reason: "closed", FenceIfMissing: true})
		return err
	}
	consume := func(key string) error {
		_, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 5, Key: key, Actor: "a", Reason: "order"})
		return err
	}
	if err := refund("late", "r-late"); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatalf("a missing consumption is still reported as not found: %v", err)
	}
	if err := consume("late"); !errors.Is(err, usecase.ErrUnitWalletFenced) {
		t.Fatalf("the late consume must be fenced: %v", err)
	}
	if lotRemaining(t, e, e.tenant, "A") != 50 {
		t.Fatal("a fenced consume charges nothing")
	}
	// The fence is durable and idempotent.
	if err := refund("late", "r-late2"); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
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
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: other, Amount: 5, Key: "late", Actor: "a", Reason: "order"}); err != nil {
		t.Fatalf("a fence is per tenant: %v", err)
	}
}

// The generic refund (platform-admin refunds, any other caller) keeps its old behaviour: not found, NO side effect. Only a
// refund that asks for it (fence_if_missing) fences, and repeating it under another refund key still leaves one fence.
func TestUnitWalletGenericRefundOfAnUnknownKeyLeavesNoFence(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantLot(t, w, e.tenant, "A", 50, day(10))
	generic := usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "admin-key", Amount: 5, Key: "g1", Actor: "a", Reason: "admin"}
	if _, err := w.Refund(ctx, generic); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatalf("unknown key: %v", err)
	}
	var fences int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM unit_wallet_fences WHERE tenant_id=$1`, e.tenant).Scan(&fences)
	if fences != 0 {
		t.Fatalf("a generic refund must not fence: %d", fences)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 5, Key: "admin-key", Actor: "a", Reason: "later"}); err != nil {
		t.Fatalf("a later consume of the key must succeed: %v", err)
	}
	fenced := usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "closed-key", Amount: 5, Key: "f1", Actor: "a", Reason: "x", FenceIfMissing: true}
	if _, err := w.Refund(ctx, fenced); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatal(err)
	}
	fenced.Key, fenced.Amount = "f2", 9 // another refund key and payload for the same missing consumption
	if _, err := w.Refund(ctx, fenced); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatal(err)
	}
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM unit_wallet_fences WHERE tenant_id=$1 AND consume_key='closed-key'`, e.tenant).Scan(&fences)
	if fences != 1 {
		t.Fatalf("fences are deduplicated by consumption key: %d", fences)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 5, Key: "closed-key", Actor: "a", Reason: "late"}); !errors.Is(err, usecase.ErrUnitWalletFenced) {
		t.Fatalf("fence_if_missing must fence: %v", err)
	}
}

func grantKind(t *testing.T, w *PostgresUnitWallet, kind usecase.UnitKind, tenant, key string, amount int64, expires *time.Time) {
	t.Helper()
	if replayed, err := w.Grant(context.Background(), usecase.UnitWalletGrant{Kind: kind, TenantID: tenant, Amount: amount, Key: key, Actor: "test", Reason: "test", ExpiresAt: expires}); err != nil || replayed {
		t.Fatalf("grant %s %s: %v %v", kind, key, replayed, err)
	}
}

func balanceOf(t *testing.T, w *PostgresUnitWallet, tenant string, kind usecase.UnitKind) int64 {
	t.Helper()
	s, err := w.Summary(context.Background(), tenant, kind)
	if err != nil {
		t.Fatal(err)
	}
	return s.Balance
}

// Photo units and video units are two balances of one wallet: one never pays for the other.
func TestUnitWalletKindsNeverSpendEachOther(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantKind(t, w, usecase.UnitPhoto, e.tenant, "order:mix", 20, day(30))
	grantKind(t, w, usecase.UnitVideo, e.tenant, "order:mix", 2, day(30)) // one purchase, ONE key, two kinds
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitVideo, TenantID: e.tenant, Amount: 3, Key: "v-too-many", Actor: "a", Reason: "video"}); !errors.Is(err, usecase.ErrUnitWalletInsufficient) {
		t.Fatalf("3 videos with 2 video units (and 20 photo units) must be refused: %v", err)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 21, Key: "p-too-many", Actor: "a", Reason: "photo"}); !errors.Is(err, usecase.ErrUnitWalletInsufficient) {
		t.Fatalf("21 photos with 20 photo units must be refused: %v", err)
	}
	if balanceOf(t, w, e.tenant, usecase.UnitPhoto) != 20 || balanceOf(t, w, e.tenant, usecase.UnitVideo) != 2 {
		t.Fatal("a refused consume changes nothing")
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitVideo, TenantID: e.tenant, Amount: 2, Key: "v-ok", Actor: "a", Reason: "video"}); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, w, e.tenant, usecase.UnitPhoto) != 20 || balanceOf(t, w, e.tenant, usecase.UnitVideo) != 0 {
		t.Fatalf("video consume touches only video: photo=%d video=%d", balanceOf(t, w, e.tenant, usecase.UnitPhoto), balanceOf(t, w, e.tenant, usecase.UnitVideo))
	}
	// the same request key in the other kind is a different operation, not a replay or a conflict
	if replayed, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 2, Key: "v-ok", Actor: "a", Reason: "photo"}); err != nil || replayed {
		t.Fatalf("same key, other kind: %v %v", replayed, err)
	}
	if replayed, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitVideo, TenantID: e.tenant, Amount: 2, Key: "v-ok", Actor: "a", Reason: "video"}); err != nil || !replayed {
		t.Fatalf("same key, same kind replays: %v %v", replayed, err)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: "credit", TenantID: e.tenant, Amount: 1, Key: "x", Actor: "a", Reason: "r"}); !errors.Is(err, usecase.ErrUnitWalletInvalid) {
		t.Fatalf("an unknown kind is invalid: %v", err)
	}
}

// FEFO is per kind: the oldest-expiring lot of THE KIND goes first, whatever the other kind holds.
func TestUnitWalletFEFOIsPerKind(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantKind(t, w, usecase.UnitPhoto, e.tenant, "p-late", 10, day(30))
	grantKind(t, w, usecase.UnitVideo, e.tenant, "v-soon", 5, day(2)) // earliest expiry overall, but another kind
	grantKind(t, w, usecase.UnitPhoto, e.tenant, "p-soon", 10, day(10))
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 12, Key: "ph", Actor: "a", Reason: "photo"}); err != nil {
		t.Fatal(err)
	}
	if lotRemaining(t, e, e.tenant, "p-soon") != 0 || lotRemaining(t, e, e.tenant, "p-late") != 8 || lotRemaining(t, e, e.tenant, "v-soon") != 5 {
		t.Fatalf("FEFO per kind: p-soon=%d p-late=%d v-soon=%d", lotRemaining(t, e, e.tenant, "p-soon"), lotRemaining(t, e, e.tenant, "p-late"), lotRemaining(t, e, e.tenant, "v-soon"))
	}
	s, err := w.Summary(ctx, e.tenant, usecase.UnitPhoto)
	if err != nil || len(s.Lots) != 1 || s.Lots[0].Remaining != 8 {
		t.Fatalf("summary lists only the kind: %+v %v", s, err)
	}
}

// A refund returns units to the lots they were taken from, in the same kind; a late consume stays fenced per kind.
func TestUnitWalletRefundRestoresTheSameKindAndFencesPerKind(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantKind(t, w, usecase.UnitPhoto, e.tenant, "p", 10, day(30))
	grantKind(t, w, usecase.UnitVideo, e.tenant, "v", 10, day(30))
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitVideo, TenantID: e.tenant, Amount: 4, Key: "job", Actor: "a", Reason: "video"}); err != nil {
		t.Fatal(err)
	}
	// a refund naming the OTHER kind finds no such consumption
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "job", Amount: 4, Key: "job-r", Actor: "a", Reason: "failed"}); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatalf("refund in the wrong kind: %v", err)
	}
	if balanceOf(t, w, e.tenant, usecase.UnitPhoto) != 10 || balanceOf(t, w, e.tenant, usecase.UnitVideo) != 6 {
		t.Fatal("nothing moved")
	}
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitVideo, TenantID: e.tenant, ConsumeKey: "job", Amount: 4, Key: "job-r2", Actor: "a", Reason: "failed"}); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, w, e.tenant, usecase.UnitPhoto) != 10 || balanceOf(t, w, e.tenant, usecase.UnitVideo) != 10 {
		t.Fatalf("refund restores video only: photo=%d video=%d", balanceOf(t, w, e.tenant, usecase.UnitPhoto), balanceOf(t, w, e.tenant, usecase.UnitVideo))
	}
	// a fence in the photo kind does not close the same key in the video kind
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "late", Amount: 1, Key: "late-r", Actor: "a", Reason: "closed", FenceIfMissing: true}); !errors.Is(err, usecase.ErrUnitWalletNotFound) {
		t.Fatal(err)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitPhoto, TenantID: e.tenant, Amount: 1, Key: "late", Actor: "a", Reason: "x"}); !errors.Is(err, usecase.ErrUnitWalletFenced) {
		t.Fatalf("fenced in its kind: %v", err)
	}
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitVideo, TenantID: e.tenant, Amount: 1, Key: "late", Actor: "a", Reason: "x"}); err != nil {
		t.Fatalf("the fence is per kind: %v", err)
	}
}

func TestUnitWalletClawbackIsPerKind(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantKind(t, w, usecase.UnitPhoto, e.tenant, "order:combo", 20, day(30))
	grantKind(t, w, usecase.UnitVideo, e.tenant, "order:combo", 2, day(30))
	if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: usecase.UnitVideo, TenantID: e.tenant, Amount: 1, Key: "vid", Actor: "a", Reason: "video"}); err != nil {
		t.Fatal(err)
	}
	ph, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitPhoto, TenantID: e.tenant, GrantKey: "order:combo", Key: "refund:combo:photo", Actor: "op", Reason: "order refund"})
	if err != nil || ph.Granted != 20 || ph.Recovered != 20 {
		t.Fatalf("photo clawback: %+v %v", ph, err)
	}
	vd, err := w.Clawback(ctx, usecase.UnitWalletClawback{Kind: usecase.UnitVideo, TenantID: e.tenant, GrantKey: "order:combo", Key: "refund:combo:video", Actor: "op", Reason: "order refund"})
	if err != nil || vd.Granted != 2 || vd.Recovered != 1 {
		t.Fatalf("video clawback recovers only what is unspent: %+v %v", vd, err)
	}
	if balanceOf(t, w, e.tenant, usecase.UnitPhoto) != 0 || balanceOf(t, w, e.tenant, usecase.UnitVideo) != 0 {
		t.Fatal("both balances are gone")
	}
}

// One consume key may be used in both kinds (a combo job): a refund of one kind only ever touches that kind's lots and cannot
// return more than that kind consumed.
func TestUnitWalletSharedConsumeKeyRefundsOnlyItsOwnKind(t *testing.T) {
	e, w, _ := walletEnv(t)
	ctx := context.Background()
	grantKind(t, w, usecase.UnitPhoto, e.tenant, "p-soon", 10, day(2))
	grantKind(t, w, usecase.UnitVideo, e.tenant, "v-late", 10, day(30))
	for _, k := range []usecase.UnitKind{usecase.UnitPhoto, usecase.UnitVideo} {
		if _, err := w.Consume(ctx, usecase.UnitWalletConsume{Kind: k, TenantID: e.tenant, Amount: 4, Key: "job", Actor: "a", Reason: "combo"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitVideo, TenantID: e.tenant, ConsumeKey: "job", Amount: 4, Key: "r-video", Actor: "a", Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	if lotRemaining(t, e, e.tenant, "p-soon") != 6 || lotRemaining(t, e, e.tenant, "v-late") != 10 {
		t.Fatalf("a video refund restores the video lot only: photo=%d video=%d", lotRemaining(t, e, e.tenant, "p-soon"), lotRemaining(t, e, e.tenant, "v-late"))
	}
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitVideo, TenantID: e.tenant, ConsumeKey: "job", Amount: 1, Key: "r-video-2", Actor: "a", Reason: "x"}); !errors.Is(err, usecase.ErrUnitWalletNotRefundable) {
		t.Fatalf("video cannot be refunded beyond its own 4 (the photo allocation is not available to it): %v", err)
	}
	if _, err := w.Refund(ctx, usecase.UnitWalletRefund{Kind: usecase.UnitPhoto, TenantID: e.tenant, ConsumeKey: "job", Amount: 4, Key: "r-photo", Actor: "a", Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	if lotRemaining(t, e, e.tenant, "p-soon") != 10 || lotRemaining(t, e, e.tenant, "v-late") != 10 {
		t.Fatal("each kind is back to its own balance")
	}
}
