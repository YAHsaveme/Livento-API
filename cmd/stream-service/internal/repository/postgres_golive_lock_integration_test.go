package repository

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func smallPoolRepo(t *testing.T, maxConns int32) (*postgresStreamRepo, *pgxpool.Pool) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(p0TestURL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &postgresStreamRepo{db: pool}, pool
}

func waitAll[T any](t *testing.T, bound time.Duration, n int, ch <-chan T) []T {
	t.Helper()
	var out []T
	deadline := time.After(bound)
	for len(out) < n {
		select {
		case v := <-ch:
			out = append(out, v)
		case <-deadline:
			t.Fatalf("only %d of %d finished within %s", len(out), n, bound)
		}
	}
	return out
}

// Review round 2, HIGH: the lock used to hold a pool connection while operation used the same
// pool. With MaxConns=2, two GoLives for different sessions took both connections and each
// operation then waited forever for a third.
func TestWithGoLiveLockCannotSelfDeadlockSmallPool(t *testing.T) {
	repo, pool := smallPoolRepo(t, 2)
	bothInside := make(chan struct{})
	var inside atomic.Int32
	done := make(chan error, 2)
	for _, session := range []string{"session-a", "session-b"} {
		go func() {
			done <- repo.WithGoLiveLock(t.Context(), "tenant-1", session+t.Name(), func() error {
				if inside.Add(1) == 2 {
					close(bothInside)
				}
				select {
				case <-bothInside: // both locks are held at the same time
				case <-time.After(5 * time.Second):
					return errors.New("second session never took its lock")
				}
				qctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var one int
				return pool.QueryRow(qctx, `SELECT 1`).Scan(&one)
			})
		}()
	}
	for _, err := range waitAll(t, 15*time.Second, 2, done) {
		if err != nil {
			t.Fatalf("operation using the pool under lock: %v", err)
		}
	}
}

func advisoryLocksHeld(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Same-session serialization on real PostgreSQL, release on error and on cancellation.
func TestWithGoLiveLockSerializesSessionAndAlwaysReleases(t *testing.T) {
	repo, pool := smallPoolRepo(t, 2)
	key := "session-" + t.Name()

	var running, maxRunning atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- repo.WithGoLiveLock(t.Context(), "tenant-1", key, func() error {
				n := running.Add(1)
				for {
					m := maxRunning.Load()
					if n <= m || maxRunning.CompareAndSwap(m, n) {
						break
					}
				}
				qctx, qcancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer qcancel()
				var one int
				err := pool.QueryRow(qctx, `SELECT 1`).Scan(&one)
				time.Sleep(20 * time.Millisecond)
				running.Add(-1)
				return err
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if maxRunning.Load() != 1 {
		t.Fatalf("same-session operations overlapped: max concurrent = %d", maxRunning.Load())
	}

	// A waiter that is cancelled gives up promptly; the holder's error still releases the lock.
	holding, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- repo.WithGoLiveLock(t.Context(), "tenant-1", key, func() error {
			close(holding)
			<-release
			return errors.New("operation failed")
		})
	}()
	<-holding
	cctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := repo.WithGoLiveLock(cctx, "tenant-1", key, func() error { return errors.New("must not run") }); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("cancelled waiter: err=%v after %s", err, time.Since(start))
	}
	close(release)
	if err := <-held; err == nil {
		t.Fatal("holder error was swallowed")
	}
	ran := false
	if err := repo.WithGoLiveLock(t.Context(), "tenant-1", key, func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("lock not released after error/cancel: ran=%v err=%v", ran, err)
	}
	for deadline := time.Now().Add(5 * time.Second); advisoryLocksHeld(t, pool) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("advisory locks leaked")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Round 3, HIGH: WithEgressStartLock (reached by the media join worker) held a pool transaction
// while its operation re-entered the pool. MaxConns=2 with two sessions starting egress at once
// took both connections and each operation then waited forever for a third.
func TestWithEgressStartLockCannotSelfDeadlockSmallPool(t *testing.T) {
	repo, pool := smallPoolRepo(t, 2)
	sessions := []*p0Env{newP0Env(t, roleOwner), newP0Env(t, roleOwner)}
	bothInside := make(chan struct{})
	var inside atomic.Int32
	done := make(chan error, 2)
	for _, e := range sessions {
		go func() {
			_, err := repo.WithEgressStartLock(t.Context(), e.tenant, e.session, func() (*domain.LiveKitEgressInfo, error) {
				if inside.Add(1) == 2 {
					close(bothInside)
				}
				select {
				case <-bothInside:
				case <-time.After(5 * time.Second):
					return nil, errors.New("second session never took its lock")
				}
				qctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var one int
				if err := pool.QueryRow(qctx, `SELECT 1`).Scan(&one); err != nil {
					return nil, err
				}
				// The operation also updates the session row, which a row lock on the lock's
				// side connection would block.
				_, err := pool.Exec(qctx, `UPDATE stream_sessions SET updated_at = now() WHERE id = $1`, e.session)
				return &domain.LiveKitEgressInfo{}, err
			})
			done <- err
		}()
	}
	for _, err := range waitAll(t, 15*time.Second, 2, done) {
		if err != nil {
			t.Fatalf("operation using the pool under lock: %v", err)
		}
	}
}

func TestWithEgressStartLockSerializesUnknownSessionAndReleases(t *testing.T) {
	repo, pool := smallPoolRepo(t, 2)
	e := newP0Env(t, roleOwner)
	var running, maxRunning atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := repo.WithEgressStartLock(t.Context(), e.tenant, e.session, func() (*domain.LiveKitEgressInfo, error) {
				if n := running.Add(1); n > maxRunning.Load() {
					maxRunning.Store(n)
				}
				time.Sleep(20 * time.Millisecond)
				running.Add(-1)
				return &domain.LiveKitEgressInfo{}, nil
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if maxRunning.Load() != 1 {
		t.Fatalf("same-session egress starts overlapped: %d", maxRunning.Load())
	}
	if _, err := repo.WithEgressStartLock(t.Context(), e.tenant, "00000000-0000-0000-0000-000000000000", func() (*domain.LiveKitEgressInfo, error) {
		t.Fatal("operation ran for an unknown session")
		return nil, nil
	}); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Fatalf("unknown session err = %v", err)
	}
	if _, err := repo.WithEgressStartLock(t.Context(), e.tenant, e.session, func() (*domain.LiveKitEgressInfo, error) {
		return nil, errors.New("boom")
	}); err == nil {
		t.Fatal("operation error swallowed")
	}
	for deadline := time.Now().Add(5 * time.Second); advisoryLocksHeld(t, pool) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("advisory locks leaked")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Terminal transitions stop egress under WithEgressLock; it must be the SAME lock as the start.
func TestWithEgressLockExcludesEgressStartForTheSameSession(t *testing.T) {
	repo, _ := smallPoolRepo(t, 2)
	e := newP0Env(t, roleOwner)
	holding, release := make(chan struct{}), make(chan struct{})
	started := make(chan error, 1)
	go func() {
		_, err := repo.WithEgressStartLock(t.Context(), e.tenant, e.session, func() (*domain.LiveKitEgressInfo, error) {
			close(holding)
			<-release
			return &domain.LiveKitEgressInfo{}, nil
		})
		started <- err
	}()
	<-holding
	cctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := repo.WithEgressLock(cctx, e.tenant, e.session, func() error { t.Error("ran while start held the lock"); return nil }); err == nil {
		t.Fatal("WithEgressLock did not wait for the egress start")
	}
	close(release)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := repo.WithEgressLock(t.Context(), e.tenant, e.session, func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("lock not released: ran=%v err=%v", ran, err)
	}
}
