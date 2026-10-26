package repository

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Real-Postgres proof of the low / exhausted credit notice. Set LIVENTO_M5_TEST_DATABASE_URL to a database
// migrated with the full chain (scripts/test-m5-postgres.sh does this in a disposable container).

type noticeEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	tenant string
	owner  string
	usedMS int64
}

func newNoticeEnv(t *testing.T, ownerEmail string) *noticeEnv {
	t.Helper()
	url := os.Getenv("LIVENTO_M5_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set LIVENTO_M5_TEST_DATABASE_URL for the balance notice Postgres suite")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := &noticeEnv{t: t, pool: pool, tenant: uuid.NewString(), owner: uuid.NewString()}
	if ownerEmail == "" {
		ownerEmail = e.owner + "@example.test"
	}
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, e.owner, ownerEmail)
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, e.owner)
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, e.tenant, e.owner)
	return e
}

func (e *noticeEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *noticeEnv) grant(ms int64, key string) {
	e.t.Helper()
	err := NewPostgresLiveCreditRepository(e.pool).InTenantTx(context.Background(), e.tenant, func(tx usecase.LiveCreditTx) error {
		_, err := tx.InsertEntry(context.Background(), e.tenant, usecase.LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: ms, ReasonCode: "test", ActorID: "test", IdempotencyKey: key, Basis: map[string]any{"available_at": "2026-01-01T00:00:00Z"}})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *noticeEnv) usage(ms int64, key string) {
	e.t.Helper()
	e.usedMS += ms
	ctx := context.Background()
	id := domain.LiveCreditIdentity{TenantID: e.tenant, BusinessSessionID: "s", RuntimeSessionID: "r", Generation: "g"}
	err := NewPostgresLiveCreditRepository(e.pool).InTenantTx(ctx, e.tenant, func(tx usecase.LiveCreditTx) error {
		if _, err := tx.InsertEntry(ctx, e.tenant, usecase.LiveCreditEntry{Identity: &id, Kind: "usage", Direction: "debit", AmountMS: ms, IdempotencyKey: key, Basis: map[string]any{}}); err != nil {
			return err
		}
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		return tx.(*liveCreditTx).SettleLots(ctx, id, []domain.LiveCreditWindow{{Start: start, End: start.Add(time.Duration(e.usedMS) * time.Millisecond)}})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// notice runs QueueBalanceNotice the way settlement does: inside a tenant transaction that is then committed.
func (e *noticeEnv) notice() error {
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, e.tenant); err != nil {
		e.t.Fatal(err)
	}
	nerr := (&liveCreditTx{tx: tx, tenantID: e.tenant}).QueueBalanceNotice(ctx)
	// the surrounding transaction must still be usable, whatever happened to the notice
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		e.t.Fatalf("the settlement transaction was poisoned by the notice: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
	return nerr
}

func (e *noticeEnv) templates() []string {
	rows, err := e.pool.Query(context.Background(), `SELECT template FROM email_outbox WHERE tenant_id = $1 ORDER BY template`, e.tenant)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestPostgresBalanceNoticeLowThenExhaustedOncePerDay(t *testing.T) {
	e := newNoticeEnv(t, "")
	e.grant(30*60*1000, "g1")
	if err := e.notice(); err != nil || len(e.templates()) != 0 {
		t.Fatalf("a healthy balance must queue nothing: err=%v rows=%v", err, e.templates())
	}
	e.usage(25*60*1000, "u1") // 5 minutes left: at or below the 10 minute threshold
	for i := 0; i < 3; i++ {  // a settlement every minute must not repeat the message
		if err := e.notice(); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(e.templates(), ","); got != "balance_low" {
		t.Fatalf("a low balance queues exactly one balance_low per day, got %q", got)
	}
	e.usage(5*60*1000, "u2") // exactly 0
	if err := e.notice(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.templates(), ","); got != "balance_low,credit_exhausted" {
		t.Fatalf("exhausted must not be swallowed by the earlier low notice, got %q", got)
	}
	var recipient string
	var balance int64
	if err := e.pool.QueryRow(context.Background(),
		`SELECT recipient_user_id::text, (payload->>'balance_ms')::bigint FROM email_outbox WHERE tenant_id = $1 AND template = 'credit_exhausted'`, e.tenant).Scan(&recipient, &balance); err != nil {
		t.Fatal(err)
	}
	if recipient != e.owner || balance != 0 {
		t.Fatalf("the owner is told, with the balance floored at 0: %s %d", recipient, balance)
	}
}

func TestPostgresBalanceNoticeNeverPoisonsTheSettlementTransaction(t *testing.T) {
	e := newNoticeEnv(t, "")
	e.grant(1000, "g1")
	// A trigger that rejects every outbox insert of this tenant makes the notice fail for real.
	fn := "m5_refuse_" + strings.ReplaceAll(e.tenant, "-", "")[:12]
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.tenant_id = '` + e.tenant + `'::uuid THEN RAISE EXCEPTION 'refused by test'; END IF; RETURN NEW; END $$`)
	e.exec(`CREATE TRIGGER ` + fn + ` BEFORE INSERT ON email_outbox FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON email_outbox`)
		_, _ = e.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+fn+`()`)
	})
	if err := e.notice(); err == nil {
		t.Fatal("the failing insert must be reported to the caller (which only logs it)")
	}
	// e.notice already proved the outer transaction still answers SELECT 1 and commits.
	if got := e.templates(); len(got) != 0 {
		t.Fatalf("the savepoint must roll the failed notice back, got %v", got)
	}
}

func TestPostgresBalanceNoticeSkipsAnOwnerAddressThatCannotBeQueued(t *testing.T) {
	// users.email is VARCHAR(255) but email_outbox.to_email VARCHAR(254): a 255 character owner is skipped, not an error.
	e := newNoticeEnv(t, strings.Repeat("a", 206)+uuid.NewString()+"@example.test") // 255 characters
	e.grant(1000, "g1")
	if err := e.notice(); err != nil || len(e.templates()) != 0 {
		t.Fatalf("skipped silently: err=%v rows=%v", err, e.templates())
	}
}

func TestPostgresBalanceNoticeSkipsInactiveOwner(t *testing.T) {
	e := newNoticeEnv(t, "")
	e.exec(`UPDATE users SET is_active = false WHERE id = $1`, e.owner)
	e.grant(1000, "g1")
	if err := e.notice(); err != nil || len(e.templates()) != 0 {
		t.Fatalf("nobody can receive it: err=%v rows=%v", err, e.templates())
	}
}
