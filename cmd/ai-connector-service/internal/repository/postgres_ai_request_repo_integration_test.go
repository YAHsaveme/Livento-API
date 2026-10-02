package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// aiRequestMigrations are the real schema files that define ai_requests.
var aiRequestMigrations = []string{
	"000001_core_auth_tenant.up.sql",
	"000011_ai_request_idempotency.up.sql",
	"000044_ai_request_non_deliverable_status.up.sql",
}

// isolatedAIRequestRepository applies the real migrations inside a uniquely
// created schema. Reading the SQL proves its shape; only a real database
// proves that concurrent claims, fences and rollbacks actually hold.
func isolatedAIRequestRepository(t *testing.T) (*postgresAIRequestRepo, string) {
	t.Helper()
	raw := os.Getenv("LIVENTO_AI_REQUEST_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_AI_REQUEST_TEST_DATABASE_URL for isolated PostgreSQL tests")
	}
	// This suite only permits an explicitly named, disposable loopback database.
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_ai_request_test" {
		t.Fatal("AI request integration tests require a loopback livento_ai_request_test database")
	}

	ctx := t.Context()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "ai_request_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	identifier := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanupCtx, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Error(err)
		}
	})

	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, name := range aiRequestMigrations {
		contents, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		// CREATE EXTENSION can race with another test binary (the usecase package
		// runs a Postgres-backed case against the same database in parallel). The
		// multi-statement Exec is one implicit transaction, so a lost race rolled back.
		var execErr error
		for try := 0; try < 10; try++ {
			if _, execErr = pool.Exec(ctx, string(contents)); execErr == nil || !isExtensionCreateRace(execErr) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if execErr != nil {
			t.Fatalf("apply %s: %v", name, execErr)
		}
	}

	tenantID := uuid.NewString()
	ownerID := uuid.NewString()
	if _, err := pool.Exec(ctx, "INSERT INTO users(id, email, password_hash) VALUES($1,$2,'fixture-hash')", ownerID, ownerID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO tenants(id, name, slug, created_by) VALUES($1,$2,$3,$4)", tenantID, "Claim Test Tenant", "claim-"+strings.ReplaceAll(tenantID, "-", ""), ownerID); err != nil {
		t.Fatal(err)
	}
	return &postgresAIRequestRepo{db: pool}, tenantID
}

func newAIRequestRecord(tenantID, idempotencyKey, requestID string) *domain.AIRequestRecord {
	now := time.Now().UTC()
	return &domain.AIRequestRecord{
		TenantID:       tenantID,
		RequestID:      requestID,
		IdempotencyKey: idempotencyKey,
		Status:         domain.AIRequestStatusProcessing,
		PayloadHash:    strings.Repeat("a", 64),
		RequestPayload: map[string]any{"text": "hello"},
		AttemptCount:   1,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

func (r *postgresAIRequestRepo) countRows(t *testing.T, tenantID, idempotencyKey string) int {
	t.Helper()
	var count int
	if err := r.db.QueryRow(t.Context(), "SELECT count(*) FROM ai_requests WHERE tenant_id=$1 AND idempotency_key=$2", tenantID, idempotencyKey).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (r *postgresAIRequestRepo) readRow(t *testing.T, tenantID, idempotencyKey string) *domain.AIRequestRecord {
	t.Helper()
	record, err := r.getAIRequest(t.Context(), tenantID, idempotencyKey)
	if err != nil {
		t.Fatal(err)
	}
	if record == nil {
		t.Fatalf("ai_requests row for %s is missing", idempotencyKey)
	}
	return record
}

// Property 1: a redelivered event cannot start a second active action. Two
// replicas claiming the same idempotency key must produce exactly one owner.
func TestPostgresAIRequestConcurrentRedeliveryClaimsOnce(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "chat-1"
	lockUntil := time.Now().UTC().Add(time.Minute)

	var (
		wait   sync.WaitGroup
		start  = make(chan struct{})
		claims = make([]*domain.AIRequestClaim, 2)
		errs   = make([]error, 2)
	)
	for i := range 2 {
		wait.Add(1)
		go func(slot int) {
			defer wait.Done()
			<-start
			claims[slot], errs[slot] = repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-"+uuid.NewString()), lockUntil)
		}(i)
	}
	close(start)
	wait.Wait()

	var owners, duplicates int
	for slot := range 2 {
		if errs[slot] != nil {
			t.Fatalf("concurrent claim %d: %v", slot, errs[slot])
		}
		switch {
		case claims[slot].Acquired:
			owners++
		case claims[slot].Duplicate:
			duplicates++
		default:
			t.Fatalf("concurrent claim %d neither acquired nor reported a duplicate: %+v", slot, claims[slot])
		}
	}
	if owners != 1 || duplicates != 1 {
		t.Fatalf("owners=%d duplicates=%d, want exactly one of each", owners, duplicates)
	}
	if got := repo.countRows(t, tenantID, key); got != 1 {
		t.Fatalf("redelivery created %d rows for one identity, want 1", got)
	}

	// The losing replica is told the work is already in flight, not that it
	// may start its own.
	loser := claims[0]
	if loser.Record.AttemptCount != 1 {
		t.Fatalf("in-flight duplicate attempt_count = %d, want 1", loser.Record.AttemptCount)
	}
}

// Property 2: a retryable outcome must not consume the stable identity.
func TestPostgresAIRetryableReleaseKeepsIdentityDeliverable(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "chat-release"
	lockUntil := time.Now().UTC().Add(time.Minute)

	first, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-1"), lockUntil)
	if err != nil || !first.Acquired {
		t.Fatalf("first claim = %+v err=%v", first, err)
	}

	released, err := repo.ReleaseAIRequestClaim(t.Context(), tenantID, key, first.Record.AttemptCount, time.Now().UTC())
	if err != nil {
		t.Fatalf("release retryable claim: %v", err)
	}
	if released.Status != domain.AIRequestStatusProcessing || released.LockedUntil != nil {
		t.Fatalf("released record = %+v, want an unlocked processing identity", released)
	}

	second, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-2"), lockUntil)
	if err != nil {
		t.Fatalf("re-claim a released identity: %v", err)
	}
	if !second.Acquired || !second.Duplicate {
		t.Fatalf("re-claim = %+v, want the released identity acquired again", second)
	}
	if second.Record.RequestID != "req-2" || second.Record.AttemptCount != 2 {
		t.Fatalf("re-claim record = %+v, want the new request and attempt 2", second.Record)
	}
}

// Property 3: a stale worker must be rejected and must not overwrite the
// newer outcome that already won.
func TestPostgresAIStaleWorkerCannotOverwriteNewerOutcome(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "chat-stale"
	now := time.Now().UTC()

	// Worker A claims with an already-expired lock, so worker B can take over.
	stale, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-a"), now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	newer, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-b"), now.Add(time.Minute))
	if err != nil || !newer.Acquired {
		t.Fatalf("newer claim = %+v err=%v", newer, err)
	}

	won, err := repo.CompleteAIRequest(t.Context(), tenantID, key, newer.Record.AttemptCount, domain.AIRequestCompletion{
		AIJobID:         "job-b",
		ResponsePayload: map[string]any{"worker": "b"},
		CompletedAt:     now,
	})
	if err != nil {
		t.Fatalf("newer worker completes: %v", err)
	}

	if _, err := repo.CompleteAIRequest(t.Context(), tenantID, key, stale.Record.AttemptCount, domain.AIRequestCompletion{
		AIJobID:         "job-a",
		ResponsePayload: map[string]any{"worker": "a"},
		CompletedAt:     now,
	}); !errors.Is(err, domain.ErrAIRequestStaleClaim) {
		t.Fatalf("stale complete error = %v, want ErrAIRequestStaleClaim", err)
	}

	current := repo.readRow(t, tenantID, key)
	if current.Status != domain.AIRequestStatusCompleted || current.AIJobID != "job-b" {
		t.Fatalf("stale worker overwrote the outcome: %+v", current)
	}
	if current.ResponsePayload["worker"] != "b" {
		t.Fatalf("response payload = %#v, want the newer worker's", current.ResponsePayload)
	}
	if !current.CompletedAt.Equal(won.CompletedAt.UTC()) {
		t.Fatalf("completed_at = %v, want the newer worker's %v", current.CompletedAt, won.CompletedAt)
	}
}

// The same fence guards the bounded-retry exhaustion outcome: an exhausted
// identity is terminal and must never be resurrected by a late worker.
func TestPostgresAIStaleWriteCannotResurrectNonDeliverableIdentity(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "chat-exhausted"
	now := time.Now().UTC()

	owner, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-a"), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	exhausted, err := repo.FailAIRequest(t.Context(), tenantID, key, owner.Record.AttemptCount, domain.AIRequestFailure{
		ErrorMessage: "delivery retry exhausted",
		FailedAt:     now,
		Status:       domain.AIRequestStatusNonDeliverable,
	})
	if err != nil {
		t.Fatalf("record bounded-retry exhaustion: %v", err)
	}
	if exhausted.Status != domain.AIRequestStatusNonDeliverable {
		t.Fatalf("status = %q, want non_deliverable", exhausted.Status)
	}

	for _, write := range []struct {
		name string
		run  func() error
	}{
		{"complete", func() error {
			_, err := repo.CompleteAIRequest(t.Context(), tenantID, key, owner.Record.AttemptCount, domain.AIRequestCompletion{AIJobID: "job-a", CompletedAt: now})
			return err
		}},
		{"fail", func() error {
			_, err := repo.FailAIRequest(t.Context(), tenantID, key, owner.Record.AttemptCount, domain.AIRequestFailure{ErrorMessage: "late", FailedAt: now})
			return err
		}},
	} {
		if err := write.run(); !errors.Is(err, domain.ErrAIRequestStaleClaim) {
			t.Fatalf("late %s of a non_deliverable identity error = %v, want ErrAIRequestStaleClaim", write.name, err)
		}
	}

	// A redelivery of the exhausted identity is also a duplicate, not a retry.
	replay, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-c"), now.Add(time.Minute))
	if err != nil {
		t.Fatalf("redeliver an exhausted identity: %v", err)
	}
	if replay.Acquired || !replay.Duplicate {
		t.Fatalf("exhausted identity re-acquired: %+v", replay)
	}
	if replay.Record.Status != domain.AIRequestStatusNonDeliverable {
		t.Fatalf("redelivery changed the terminal status to %q", replay.Record.Status)
	}
}

// The release path only touches a claim that is still in progress, so it
// cannot strip the lock off a resolved identity.
func TestPostgresAIReleaseRequiresInProgressClaim(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "chat-release-done"
	now := time.Now().UTC()

	owner, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-a"), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CompleteAIRequest(t.Context(), tenantID, key, owner.Record.AttemptCount, domain.AIRequestCompletion{AIJobID: "job-a", CompletedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReleaseAIRequestClaim(t.Context(), tenantID, key, owner.Record.AttemptCount, now); !errors.Is(err, domain.ErrAIRequestStaleClaim) {
		t.Fatalf("release of a completed identity error = %v, want ErrAIRequestStaleClaim", err)
	}
}

// A write against an identity that was never created must be told so, rather
// than being reported as a lost claim.
func TestPostgresAIWriteOnUnknownIdentityReportsNotFound(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	now := time.Now().UTC()

	if _, err := repo.CompleteAIRequest(t.Context(), tenantID, "never-created", 1, domain.AIRequestCompletion{CompletedAt: now}); !errors.Is(err, domain.ErrAIRequestNotFound) {
		t.Fatalf("complete on an unknown identity error = %v, want ErrAIRequestNotFound", err)
	}
	if _, err := repo.ReleaseAIRequestClaim(t.Context(), tenantID, "never-created", 1, now); !errors.Is(err, domain.ErrAIRequestNotFound) {
		t.Fatalf("release on an unknown identity error = %v, want ErrAIRequestNotFound", err)
	}
	if repo.countRows(t, tenantID, "never-created") != 0 {
		t.Fatal("a rejected write created a row")
	}
}

// Property 4: a failed claim must leave no partial row behind. A rejected
// insert writes nothing, and a reclaim that fails mid-transaction rolls back
// its attempt counter instead of leaving the identity half-claimed.
func TestPostgresAIFailedClaimLeavesNoPartialRow(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)

	// The payload hash must be 64 lowercase hex characters, so this insert
	// fails inside the claim transaction.
	rejected := newAIRequestRecord(tenantID, "chat-bad-hash", "req-bad")
	rejected.PayloadHash = "not-a-hash"
	if _, err := repo.ClaimAIRequest(t.Context(), rejected, time.Now().UTC().Add(time.Minute)); err == nil {
		t.Fatal("claim with an invalid payload hash was accepted")
	}
	if got := repo.countRows(t, tenantID, "chat-bad-hash"); got != 0 {
		t.Fatalf("failed claim left %d partial rows, want 0", got)
	}

	// A reclaim that fails after the UPDATE has already staged
	// attempt_count + 1 must roll the whole transaction back.
	expired := newAIRequestRecord(tenantID, "chat-expired", "req-expired")
	first, err := repo.ClaimAIRequest(t.Context(), expired, time.Now().UTC().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	owner := newAIRequestRecord(tenantID, "chat-claimed", "req-claimed")
	if _, err := repo.ClaimAIRequest(t.Context(), owner, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// The expired lock routes this claim into the reclaim UPDATE, which would
	// take a request_id another identity already owns.
	colliding := newAIRequestRecord(tenantID, "chat-expired", "req-claimed")
	if _, err := repo.ClaimAIRequest(t.Context(), colliding, time.Now().UTC().Add(2*time.Minute)); err == nil {
		t.Fatal("reclaim onto a request_id owned by another identity was accepted")
	}

	current := repo.readRow(t, tenantID, "chat-expired")
	if current.AttemptCount != 1 {
		t.Fatalf("attempt_count = %d, want the failed reclaim rolled back to 1", current.AttemptCount)
	}
	if current.RequestID != "req-expired" || current.Status != domain.AIRequestStatusProcessing {
		t.Fatalf("failed reclaim partially applied: %+v", current)
	}
	if current.LockedUntil == nil || !current.LockedUntil.Equal(first.Record.LockedUntil.UTC()) {
		t.Fatalf("locked_until = %v, want the original %v preserved", current.LockedUntil, first.Record.LockedUntil)
	}
}

// Reviewer repro for the claim-owner fence (independent review #43, finding
// F2), promoted into the suite. The stale-worker tests above only cover a
// newer worker that has already resolved the identity; these two cover a newer
// claim that is still in flight, which is the case a terminal-status fence
// cannot see. Each asserts the reviewer contract (a stale write must fail) plus
// the error identity callers branch on, ErrAIRequestStaleClaim.

// TestReviewStaleWorkerCompletesWhileNewerClaimInFlight: worker A's lock
// expired and worker B took the claim over, but B has not finished. A must
// still be refused, so the older attempt cannot win.
func TestReviewStaleWorkerCompletesWhileNewerClaimInFlight(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "review-stale-inflight"
	now := time.Now().UTC()
	stale, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-a"), now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	b, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-b"), now.Add(time.Minute))
	if err != nil || !b.Acquired {
		t.Fatalf("B claim %+v %v", b, err)
	}
	// Stale worker A (lock expired, B now owns the claim) completes first.
	_, err = repo.CompleteAIRequest(t.Context(), tenantID, key, stale.Record.AttemptCount, domain.AIRequestCompletion{AIJobID: "job-a", CompletedAt: now})
	if !errors.Is(err, domain.ErrAIRequestStaleClaim) {
		t.Errorf("stale worker A completed while B still owns the claim: err = %v, want ErrAIRequestStaleClaim", err)
	}

	// B still owns the claim, so it can still resolve it.
	if _, err := repo.CompleteAIRequest(t.Context(), tenantID, key, b.Record.AttemptCount, domain.AIRequestCompletion{AIJobID: "job-b", CompletedAt: now}); err != nil {
		t.Fatalf("the claim holder must still complete: %v", err)
	}
}

// TestReviewStaleWorkerReleasesNewerClaim: a stale worker that got a retryable
// outcome must not clear the lock a newer worker still holds, because a third
// worker would then acquire a second concurrent active claim.
func TestReviewStaleWorkerReleasesNewerClaim(t *testing.T) {
	repo, tenantID := isolatedAIRequestRepository(t)
	key := "review-stale-release"
	now := time.Now().UTC()
	stale, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-a"), now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	b, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-b"), now.Add(time.Minute))
	if err != nil || !b.Acquired {
		t.Fatalf("B claim %+v %v", b, err)
	}
	// Stale A gets not_ready and releases: this must not clear B's live lock.
	if _, err := repo.ReleaseAIRequestClaim(t.Context(), tenantID, key, stale.Record.AttemptCount, now); !errors.Is(err, domain.ErrAIRequestStaleClaim) {
		t.Errorf("stale release error = %v, want ErrAIRequestStaleClaim", err)
	}
	c, err := repo.ClaimAIRequest(t.Context(), newAIRequestRecord(tenantID, key, "req-c"), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if c.Acquired {
		t.Errorf("OWNER-FENCE GAP: third worker C acquired while B still in flight (two concurrent active deliveries)")
	}

	// The claim holder's own release is still honoured, so a retryable
	// outcome does not get stuck.
	if _, err := repo.ReleaseAIRequestClaim(t.Context(), tenantID, key, b.Record.AttemptCount, now); err != nil {
		t.Fatalf("the claim holder must still be able to release: %v", err)
	}
}

// isExtensionCreateRace is true only for the unique violation two concurrent
// CREATE EXTENSION statements produce, matched by SQLSTATE and constraint.
func isExtensionCreateRace(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "pg_extension_name_index"
}
