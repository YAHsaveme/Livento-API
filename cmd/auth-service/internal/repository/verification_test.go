package repository

import (
	"context"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

func completionRepo(t *testing.T) (*postgresAuthRepo, *domain.User) {
	t.Helper()
	dsn := os.Getenv("LIVENTO_COMPLETION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVENTO_COMPLETION_TEST_DATABASE_URL for isolated PG verification tests")
	}
	parsed, parseErr := url.Parse(dsn)
	if parseErr != nil || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "5432" || (parsed.Path != "/completion_test" && parsed.Path != "/livento_completion_verify") {
		t.Fatal("completion tests require isolated loopback55432")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	repo := NewPostgresAuthRepo(pool).(*postgresAuthRepo)
	user := &domain.User{Email: uuid.NewString() + "@invalid.test", PasswordHash: "sensitive-hash-never-export", FullName: "Tester", LegalVersion: "2026-10-21"}
	if err = repo.CreateUser(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	return repo, user
}
func TestCompletionVerificationAttemptsExpiryAndReplay(t *testing.T) {
	r, u := completionRepo(t)
	ctx := t.Context()
	if ok, err := r.IssueVerification(ctx, u.ID, u.Email, "hash"); err != nil || !ok {
		t.Fatalf("issue: %v %v", ok, err)
	}
	if ok, err := r.IssueVerification(ctx, u.ID, u.Email, "replacement"); err != nil || ok {
		t.Fatalf("resend throttle: %v %v", ok, err)
	}
	for range 5 {
		if ok, err := r.ConsumeVerification(ctx, u.ID, u.Email, "wrong"); err != nil || ok {
			t.Fatalf("wrong: %v %v", ok, err)
		}
	}
	if ok, err := r.ConsumeVerification(ctx, u.ID, u.Email, "hash"); err != nil || ok {
		t.Fatalf("exhausted code accepted: %v %v", ok, err)
	}
	if _, err := r.db.Exec(ctx, `UPDATE account_email_verifications SET sent_at=now()-interval '2 minutes' WHERE user_id=$1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.IssueVerification(ctx, u.ID, u.Email, "fresh"); err != nil || !ok {
		t.Fatalf("fresh: %v %v", ok, err)
	}
	if _, err := r.db.Exec(ctx, `UPDATE account_email_verifications SET expires_at=now()-interval '1 second' WHERE user_id=$1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.ConsumeVerification(ctx, u.ID, u.Email, "fresh"); err != nil || ok {
		t.Fatalf("expired: %v %v", ok, err)
	}
}
func TestCompletionVerificationConcurrentOnceAndPrivateExport(t *testing.T) {
	r, u := completionRepo(t)
	ctx := context.Background()
	if _, err := r.IssueVerification(ctx, u.ID, u.Email, "correct"); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.ConsumeVerification(ctx, u.ID, "different@invalid.test", "correct"); err != nil || ok {
		t.Fatalf("email mismatch: %v %v", ok, err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			ok, err := r.ConsumeVerification(ctx, u.ID, u.Email, "correct")
			if err != nil {
				t.Error(err)
			}
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("one code must verify once; wins=%d", wins.Load())
	}
	read, err := r.GetUserByID(ctx, u.ID)
	if err != nil || read.EmailVerifiedAt == nil {
		t.Fatalf("verified state not persisted: %v", err)
	}
	if err = r.AcceptLegal(ctx, u.ID, "2026-10-21"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = r.db.QueryRow(ctx, `SELECT count(*) FROM account_legal_consents WHERE user_id=$1`, u.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("consent replay: n%d err%v", n, err)
	}
	raw, err := r.ExportAccount(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{u.PasswordHash, "password_hash", "token_hash", "google_id"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("private field entered export: %s", secret)
		}
	}
}
func TestCompletionLoginBackoffSharedAcrossIPAndEmailCase(t *testing.T) {
	repo, clock := newOTPRepo(t)
	ctx := t.Context()
	for range 5 {
		if err := repo.LoginFailed(ctx, " User@Example.com "); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := repo.LoginBlocked(ctx, "user@example.com"); err != nil || !ok {
		t.Fatalf("shared canonical account guard: %v %v", ok, err)
	}
	if ok, err := repo.LoginBlocked(ctx, "other@example.com"); err != nil || ok {
		t.Fatalf("other account blocked: %v %v", ok, err)
	}
	clock.FastForward(15*time.Minute + time.Second)
	if ok, err := repo.LoginBlocked(ctx, "user@example.com"); err != nil || ok {
		t.Fatalf("temporary block must expire: %v %v", ok, err)
	}
	if err := repo.LoginFailed(ctx, "user@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := repo.LoginSucceeded(ctx, "user@example.com"); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.LoginBlocked(ctx, "user@example.com"); err != nil || ok {
		t.Fatalf("success reset: %v %v", ok, err)
	}
}
