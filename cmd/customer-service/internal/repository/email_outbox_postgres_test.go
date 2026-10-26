package repository

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Real-Postgres suite for the system email queue. Set LIVENTO_M5_TEST_DATABASE_URL to a database
// migrated with the full chain (scripts/test-m5-postgres.sh does this in a disposable container).
//
// Like the settlement suite, this repository does not set app.current_tenant: production connects
// with a role that bypasses the payment policies, and the outbox worker must scan across tenants to
// send system email. Tenant isolation is therefore asserted at the query level, not via RLS.

type outboxEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	tenant string
	user   string
}

func newOutboxEnv(t *testing.T) *outboxEnv {
	t.Helper()
	url := os.Getenv("LIVENTO_M5_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set LIVENTO_M5_TEST_DATABASE_URL for the M5 email outbox Postgres suite")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	env := &outboxEnv{t: t, pool: pool, tenant: uuid.NewString(), user: uuid.NewString()}
	env.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, env.user, env.user+"@example.test")
	env.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, env.tenant, "t-"+env.tenant, env.user)
	env.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, env.tenant, env.user)
	return env
}

func (e *outboxEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *outboxEnv) repo() *PostgresRepository { return NewPostgresRepository(e.pool) }

// outboxRollback runs fn in a transaction and always returns the connection to the pool. A test that
// calls t.Fatal while holding a transaction would otherwise leave the pool waiting on it at cleanup,
// turning an assertion failure into a ten-minute hang instead of a readable report.
func (e *outboxEnv) outboxRollback(fn func(ctx context.Context, tx pgx.Tx)) {
	e.t.Helper()
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // also runs when fn calls t.Fatal (Goexit unwinds defers)
	fn(ctx, tx)
}

// outboxCommit is the same, but keeps the work.
func (e *outboxEnv) outboxCommit(fn func(ctx context.Context, tx pgx.Tx)) {
	e.t.Helper()
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fn(ctx, tx)
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
}

// isolate pushes every other queued message out of the due window. The suite shares one database, so
// without this a claim of "the next due message" could return a row another test left behind and the
// assertions below would be about the wrong message.
func (e *outboxEnv) isolate(id string) {
	e.t.Helper()
	// Rows another test left in 'sending' are swept back to pending by ReclaimExpiredLeases, so they
	// have to be pushed out of the due window too, and not only the ones already pending.
	e.exec(`UPDATE email_outbox SET next_attempt_at = now() + interval '1 day'
	        WHERE id <> $1 AND status IN ('pending', 'sending')`, id)
}

// seed queues one message directly and returns its id. The dedupe key is unique across the shared
// database, so it is derived from a random id.
func (e *outboxEnv) seed(template, toEmail string, due time.Time) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO email_outbox (id, tenant_id, recipient_user_id, to_email, template, dedupe_key, next_attempt_at)
	        VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, e.tenant, e.user, toEmail, template, "k:"+id, due)
	return id
}

func (e *outboxEnv) row(id string) domain.SystemEmail {
	e.t.Helper()
	row := e.pool.QueryRow(context.Background(), `SELECT `+emailColumns+` FROM email_outbox WHERE id = $1`, id)
	email, err := scanSystemEmail(row)
	if err != nil {
		e.t.Fatal(err)
	}
	return *email
}

// Enqueue is the producer's path: it must write inside the caller's transaction and treat a repeated
// dedupe key as a replay, not as an error that rolls the settlement back.
func TestPostgresEnqueueIsIdempotentPerDedupeKeyAndRecipient(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()

	enqueue := func(email domain.NewSystemEmail) {
		e.t.Helper()
		e.outboxCommit(func(ctx context.Context, tx pgx.Tx) {
			if err := repo.Enqueue(ctx, tx, email); err != nil {
				e.t.Fatalf("enqueue must absorb a replay: %v", err)
			}
		})
	}
	count := func(key string) int {
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE dedupe_key = $1`, key).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		return n
	}

	key := "credit_granted:" + uuid.NewString() + ":" + e.user
	base := domain.NewSystemEmail{
		TenantID: e.tenant, RecipientUserID: e.user, ToEmail: "owner@example.test",
		Template: domain.TemplateCreditGranted, Payload: map[string]any{"credit_minutes": int64(10)}, DedupeKey: key,
	}
	enqueue(base)
	enqueue(base) // the same event delivered twice
	if n := count(key); n != 1 {
		t.Fatalf("one event queues one message, got %d", n)
	}

	// A second recipient is a different message, even for the same event. It has to be a real user
	// (the column is a foreign key), so this test creates one.
	second := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, second, second+"@example.test")
	other := base
	other.RecipientUserID = second
	other.ToEmail = second + "@example.test"
	other.DedupeKey = key + ":second"
	enqueue(other)
	if n := count(key + ":second"); n != 1 {
		t.Fatalf("a second recipient is its own message, got %d", n)
	}
}

// Two workers must never take the same message. This is the SKIP LOCKED guarantee, exercised with two
// real connections holding real row locks.
func TestPostgresTwoWorkersNeverClaimTheSameMessage(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	// Earlier producers (including the real balance-notice suite) leave due
	// messages behind. Keep this proof about the six rows it owns.
	e.isolate(uuid.Nil.String())

	const messages = 6
	ids := make(map[string]bool, messages)
	for index := 0; index < messages; index++ {
		ids[e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))] = true
	}

	// Worker A holds a transaction open, so its claimed rows stay locked while worker B runs.
	var claimedByA, claimedByB []domain.SystemEmail
	e.outboxRollback(func(ctx context.Context, tx pgx.Tx) {
		var err error
		claimedByA, err = claimInTx(ctx, tx, repo, 3)
		if err != nil {
			t.Fatal(err)
		}
		// Worker B is a second connection: it must walk past A's locked rows, not block on them.
		claimedByB, err = repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 3)
		if err != nil {
			t.Fatal(err)
		}
	})

	if len(claimedByA) == 0 {
		t.Fatal("the first worker must claim something for this test to mean anything")
	}
	seen := map[string]bool{}
	for _, email := range append(claimedByA, claimedByB...) {
		if seen[email.ID] {
			t.Fatalf("message %s was claimed twice", email.ID)
		}
		seen[email.ID] = true
		if !ids[email.ID] {
			t.Fatalf("claimed a message that was never queued: %s", email.ID)
		}
	}
}

// claimInTx runs the claim inside an existing transaction so a second connection sees it as locked.
func claimInTx(ctx context.Context, tx pgx.Tx, repo *PostgresRepository, limit int) ([]domain.SystemEmail, error) {
	rows, err := tx.Query(ctx, `
		UPDATE email_outbox
		SET status = 'sending', attempts = attempts + 1, locked_until = $2
		WHERE id IN (
			SELECT id FROM email_outbox
			WHERE status = 'pending' AND next_attempt_at <= $1
			ORDER BY next_attempt_at, created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+emailColumns, time.Now(), time.Now().Add(time.Minute), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claimed []domain.SystemEmail
	for rows.Next() {
		email, err := scanSystemEmail(rows)
		if err != nil {
			return nil, err
		}
		claimed = append(claimed, *email)
	}
	return claimed, rows.Err()
}

// A worker that dies mid-send leaves a 'sending' row. The lease sweep must return it to pending and it
// must be claimable again: that is the at-least-once promise.
func TestPostgresExpiredLeaseIsReclaimedAndSentAgain(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)

	claimed, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %d", err, len(claimed))
	}
	// The worker dies here: no result is written. Time passes beyond the lease.
	if _, err := repo.ReclaimExpiredLeases(ctx, time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.isolate(id)
	if got := e.row(id).Status; got != domain.SystemEmailPending {
		t.Fatalf("a lapsed lease returns the message to pending, got %q", got)
	}
	if got := e.row(id).LockedUntil; got != nil {
		t.Fatalf("the released row must hold no lease, got %v", got)
	}

	again, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(again) != 1 {
		t.Fatalf("the message must be sendable again: %v %d", err, len(again))
	}
	if again[0].ID != id {
		t.Fatalf("this test must reason about its own message, got %s", again[0].ID)
	}
	if again[0].Attempts != claimed[0].Attempts+1 {
		t.Fatalf("the reclaim must mint a new lease token: %d then %d", claimed[0].Attempts, again[0].Attempts)
	}
}

// The lease token is the whole reason a stale worker cannot lie: after a takeover its attempt count no
// longer matches, so both its success and its failure writes must be refused.
func TestPostgresStaleWorkerCannotResolveANewerClaim(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)

	stale, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(stale) != 1 {
		t.Fatalf("first claim: %v %d", err, len(stale))
	}
	if _, err := repo.ReclaimExpiredLeases(ctx, time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.isolate(id) // the sweep is table-wide: keep the second claim pointed at our row
	fresh, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(fresh) != 1 {
		t.Fatalf("second claim: %v %d", err, len(fresh))
	}
	if fresh[0].ID != id || stale[0].ID != id {
		t.Fatalf("this test must reason about its own message, got %s then %s", stale[0].ID, fresh[0].ID)
	}

	updated, err := repo.MarkSent(ctx, id, stale[0].Attempts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if updated {
		t.Fatal("a worker whose lease lapsed must not mark the message delivered")
	}
	if got := e.row(id).Status; got != domain.SystemEmailSending {
		t.Fatalf("the newer claim still owns the row, got %q", got)
	}
	if updated, err := repo.MarkAttempt(ctx, id, stale[0].Attempts, true, time.Now(), "stale"); err != nil || updated {
		t.Fatalf("a stale worker must not park the message either (updated=%v err=%v)", updated, err)
	}
	if updated, err := repo.MarkSent(ctx, id, fresh[0].Attempts, time.Now()); err != nil || !updated {
		t.Fatalf("the current holder must still be able to finish (updated=%v err=%v)", updated, err)
	}
}

// A data-deletion request must win a race against an in-flight send: the row turns cancelled, the
// worker's late result write is refused, and the message is never selected again.
func TestPostgresCancellationDuringSendWinsAndIsNotResent(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)

	claimed, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %d", err, len(claimed))
	}
	if _, err := repo.CancelForRecipient(ctx, e.user, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	if got := e.row(id).Status; got != domain.SystemEmailCancelled {
		t.Fatalf("the cancellation must apply to the in-flight row, got %q", got)
	}

	if updated, err := repo.MarkSent(ctx, id, claimed[0].Attempts, time.Now()); err != nil || updated {
		t.Fatalf("a cancelled row must not be resolved by the worker (updated=%v err=%v)", updated, err)
	}
	if got := e.row(id).Status; got != domain.SystemEmailCancelled {
		t.Fatalf("the row stays cancelled, got %q", got)
	}
	if got := e.row(id).SentAt; got != nil {
		t.Fatalf("a cancelled message must not carry a sent timestamp, got %v", got)
	}

	// Even after its lease lapses, a cancelled message is never claimed again.
	if _, err := repo.ReclaimExpiredLeases(ctx, time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	again, err := repo.ClaimDueEmails(ctx, time.Now().Add(2*time.Minute), time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, email := range again {
		if email.ID == id {
			t.Fatal("a cancelled message must never be selected for sending again")
		}
	}
}

// Retention applies to every terminal state and to none of the live ones.
func TestPostgresRetentionDeletesEveryTerminalState(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	old := time.Now().AddDate(0, 0, -60)

	sent := e.seed(domain.TemplateBalanceLow, "owner@example.test", old)
	dead := e.seed(domain.TemplateBalanceLow, "owner@example.test", old)
	cancelled := e.seed(domain.TemplateBalanceLow, "owner@example.test", old)
	pending := e.seed(domain.TemplateBalanceLow, "owner@example.test", old)

	e.exec(`UPDATE email_outbox SET status='sent', sent_at=now(), created_at=$2 WHERE id=$1`, sent, old)
	e.exec(`UPDATE email_outbox SET status='dead', created_at=$2 WHERE id=$1`, dead, old)
	e.exec(`UPDATE email_outbox SET status='cancelled', created_at=$2 WHERE id=$1`, cancelled, old)
	e.exec(`UPDATE email_outbox SET created_at=$2 WHERE id=$1`, pending, old)

	deleted, err := repo.DeleteTerminalBefore(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 3 {
		t.Fatalf("retention removes sent, dead and cancelled, got %d", deleted)
	}
	var remaining int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE id = $1`, pending).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatal("a message that was never delivered must survive retention")
	}
}

// The recipient lookup is the one query that decides who hears about a tenant's money: it must follow
// the configured role rule, skip unusable accounts, and never cross a tenant boundary.
func TestPostgresRecipientLookupIsPerTenantAndRole(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()

	admin := uuid.NewString()
	inactive := uuid.NewString()
	blank := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, admin, admin+"@example.test")
	e.exec(`INSERT INTO users (id, email, password_hash, is_active) VALUES ($1, $2, 'x', FALSE)`, inactive, inactive+"@example.test")
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'admin')`, e.tenant, inactive)
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, '', 'x')`, blank)
	member := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, member, member+"@example.test")
	// The tenant already has its single owner (created by newOutboxEnv): a second one is rejected by
	// uq_tenant_single_owner. This test exercises the role rule, not the owner rule.
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'admin'), ($1, $3, 'admin'), ($1, $4, 'member')`,
		e.tenant, admin, blank, member)

	// Another tenant's owner must never appear.
	otherTenant, otherUser := uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, otherUser, otherUser+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'O', $2, $3)`, otherTenant, "o-"+otherTenant, otherUser)
	e.exec(`INSERT INTO tenant_members (tenant_id, user_id, role) VALUES ($1, $2, 'owner')`, otherTenant, otherUser)

	var ownersOnly, withAdmins []domain.EmailRecipient
	e.outboxRollback(func(ctx context.Context, tx pgx.Tx) {
		var err error
		ownersOnly, err = repo.LookupRecipients(ctx, tx, e.tenant, false)
		if err != nil {
			t.Fatal(err)
		}
		withAdmins, err = repo.LookupRecipients(ctx, tx, e.tenant, true)
		if err != nil {
			t.Fatal(err)
		}
	})

	for _, recipient := range ownersOnly {
		if recipient.Role != "owner" {
			t.Fatalf("with admins disabled only the owner is a recipient, got %q", recipient.Role)
		}
		if recipient.UserID == otherUser {
			t.Fatal("a recipient lookup must never cross the tenant boundary")
		}
	}

	roles := map[string]bool{}
	for _, recipient := range withAdmins {
		roles[recipient.Role] = true
		if recipient.UserID == inactive {
			t.Fatal("an inactive account must not be queued for email")
		}
		if recipient.UserID == blank {
			t.Fatal("an account with no address must not be queued for email")
		}
		if recipient.UserID == otherUser {
			t.Fatal("a recipient lookup must never cross the tenant boundary")
		}
	}
	if !roles["admin"] {
		t.Fatal("the configured flag must widen the recipient list to admins")
	}
}

// The port is only useful if it truly writes inside the caller's transaction: a rolled back
// settlement must leave no email behind, or a customer would be told about money nobody took.
func TestPostgresEnqueueRollsBackWithItsTransaction(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	key := "payment_received:" + uuid.NewString() + ":" + e.user

	e.outboxRollback(func(ctx context.Context, tx pgx.Tx) {
		if err := repo.Enqueue(ctx, tx, domain.NewSystemEmail{
			TenantID: e.tenant, RecipientUserID: e.user, ToEmail: "owner@example.test",
			Template: domain.TemplatePaymentReceived, DedupeKey: key,
		}); err != nil {
			t.Fatalf("enqueue with no payload must still be an object: %v", err)
		}
		// A message with no render data is legitimate and must be storable as an empty object.
		if err := repo.Enqueue(ctx, tx, domain.NewSystemEmail{
			TenantID: e.tenant, RecipientUserID: e.user, ToEmail: "owner@example.test",
			Template: domain.TemplateCreditExhausted, Payload: nil, DedupeKey: key + ":empty",
		}); err != nil {
			t.Fatalf("a template that needs no data must queue with an empty payload: %v", err)
		}
	})

	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE dedupe_key IN ($1, $2)`, key, key+":empty").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a rolled back settlement must not leave a queued email")
	}
}

// MarkAttempt on real PostgreSQL: with a matching token and dead=false, it must transition the row
// back to pending, schedule next_attempt_at, and store multi-byte UTF-8 error reasons without truncation corruption.
func TestPostgresMarkAttemptSchedulesRetryWithMatchingToken(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)

	claimed, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim failed: %v", err)
	}

	next := time.Now().Add(5 * time.Minute)
	vietnameseReason := "Lỗi kết nối máy chủ gửi thư: cổng không phản hồi (thử lại sau 5 phút)"
	updated, err := repo.MarkAttempt(ctx, id, claimed[0].Attempts, false, next, vietnameseReason)
	if err != nil {
		t.Fatalf("MarkAttempt failed: %v", err)
	}
	if !updated {
		t.Fatal("MarkAttempt with matching token must update the row")
	}

	row := e.row(id)
	if row.Status != domain.SystemEmailPending {
		t.Fatalf("row must return to pending for retry, got %q", row.Status)
	}
	if row.LockedUntil != nil {
		t.Fatalf("locked_until must be cleared, got %v", row.LockedUntil)
	}
	if row.LastError != vietnameseReason {
		t.Fatalf("UTF-8 error reason must be preserved, got %q", row.LastError)
	}
}

// IsClaimValid checks that the row is still sending with the caller's attempt token.
func TestPostgresIsClaimValidDetectsCancellation(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)

	claimed, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim failed: %v", err)
	}

	valid, err := repo.IsClaimValid(ctx, id, claimed[0].Attempts)
	if err != nil || !valid {
		t.Fatalf("claimed row must be valid before cancellation: valid=%v err=%v", valid, err)
	}

	// User requests cancellation.
	if _, err := repo.CancelForRecipient(ctx, e.user, "owner@example.test"); err != nil {
		t.Fatal(err)
	}

	// Now IsClaimValid must report false immediately, stopping the send before SMTP is called.
	valid, err = repo.IsClaimValid(ctx, id, claimed[0].Attempts)
	if err != nil {
		t.Fatal(err)
	}
	if valid {
		t.Fatal("a cancelled row must no longer be valid for send")
	}
}

// A data-deletion request removes the rows (scripts/ops/erase-tenant.sql deletes every tenant row, the outbox
// included). A worker that already claimed one must neither transmit it nor bring it back.
func TestPostgresDeletedRowIsNeitherValidForSendNorResurrected(t *testing.T) {
	e := newOutboxEnv(t)
	repo := e.repo()
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)
	claimed, err := repo.ClaimDueEmails(ctx, time.Now(), time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim failed: %v", err)
	}
	e.exec(`DELETE FROM email_outbox WHERE id = $1`, id) // what the erasure does

	if valid, err := repo.IsClaimValid(ctx, id, claimed[0].Attempts); err != nil || valid {
		t.Fatalf("a deleted row must not be valid for send: valid=%v err=%v", valid, err)
	}
	if updated, err := repo.MarkSent(ctx, id, claimed[0].Attempts, time.Now()); err != nil || updated {
		t.Fatalf("a deleted row must not be resolved (updated=%v err=%v)", updated, err)
	}
	if updated, err := repo.MarkAttempt(ctx, id, claimed[0].Attempts, false, time.Now().Add(time.Minute), "x"); err != nil || updated {
		t.Fatalf("a deleted row must not be rescheduled (updated=%v err=%v)", updated, err)
	}
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the row must stay deleted: n=%d err=%v", n, err)
	}
}

// The worker scans across tenants and is NOT scoped by app.current_tenant, so it only works for a login that is not
// subject to the row policy (the table owner, which is how customer-service already reads payment_orders). A
// least-privilege login with plain table grants would see no row at all: that is documented in the runbook and
// pinned here, so choosing such a login is a deliberate decision and never a silent stop of all delivery.
func TestPostgresWorkerNeedsALoginThatIsNotSubjectToTheTenantPolicy(t *testing.T) {
	e := newOutboxEnv(t)
	ctx := context.Background()
	id := e.seed(domain.TemplateBalanceLow, "owner@example.test", time.Now().Add(-time.Minute))
	e.isolate(id)

	const role = "m5_least_privilege_worker"
	e.exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + role + `') THEN
		CREATE ROLE ` + role + ` LOGIN PASSWORD 'pw' NOSUPERUSER NOBYPASSRLS; END IF; END $$`)
	e.exec(`GRANT SELECT, UPDATE ON email_outbox TO ` + role)
	u, err := url.Parse(os.Getenv("LIVENTO_M5_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "pw")
	limited, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(limited.Close)

	claimed, err := NewPostgresRepository(limited).ClaimDueEmails(ctx, time.Now(), time.Minute, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 0 {
		t.Fatalf("a login subject to the tenant policy must see no row (got %d): the worker needs the owner login", len(claimed))
	}
	if got := e.row(id).Status; got != domain.SystemEmailPending {
		t.Fatalf("the row must be untouched, got %q", got)
	}
}
