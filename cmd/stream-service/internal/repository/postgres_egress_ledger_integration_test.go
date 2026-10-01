package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
)

// Durable egress ledger (migration 000046) on real PostgreSQL, as the table owner and as a
// non-owner role: record, list active, stop_pending with backoff, stopped.
func TestEgressLedgerRecordPendingBackoffAndStopped(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		repo := &postgresStreamRepo{db: e.app}
		if ids, err := repo.ActiveEgressRecords(ctx, e.tenant, e.session); err != nil || len(ids) != 0 {
			t.Fatalf("fresh session: %v %v", ids, err)
		}
		for range 2 { // idempotent
			if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_1"); err != nil {
				t.Fatal(err)
			}
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 1 || ids[0] != "EG_1" {
			t.Fatalf("active = %v", ids)
		}
		if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, "livekit unavailable"); err != nil {
			t.Fatal(err)
		}
		var state string
		var attempts int
		var wait time.Duration
		var seconds float64
		if err := e.db.QueryRow(ctx, `SELECT state, attempts, extract(epoch FROM next_attempt_at - now())
			FROM session_egress_ledger WHERE stream_session_id = $1`, e.session).Scan(&state, &attempts, &seconds); err != nil {
			t.Fatal(err)
		}
		wait = time.Duration(seconds * float64(time.Second))
		if state != "stop_pending" || attempts != 1 || wait < 20*time.Second || wait > 40*time.Second {
			t.Fatalf("pending row: state=%s attempts=%d next in %s, want stop_pending/1/~30s", state, attempts, wait)
		}
		if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, "again"); err != nil {
			t.Fatal(err)
		}
		if err := e.db.QueryRow(ctx, `SELECT extract(epoch FROM next_attempt_at - now()) FROM session_egress_ledger WHERE stream_session_id = $1`, e.session).Scan(&seconds); err != nil || seconds < 50 {
			t.Fatalf("second failure backs off %.0fs, want ~60s (%v)", seconds, err)
		}
		if err := repo.MarkEgressStopped(ctx, e.tenant, e.session); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 0 {
			t.Fatalf("stopped egress still active: %v", ids)
		}
	})
}

// The reconciler's query: terminal sessions only, past the 10 s grace, due rows only, one item per session.
func TestEgressLedgerListsOnlyDueTerminalSessions(t *testing.T) {
	e := newP0Env(t, roleOwner)
	ctx := context.Background()
	repo := &postgresStreamRepo{db: e.db}
	if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_1"); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_2"); err != nil {
		t.Fatal(err)
	}
	has := func(now time.Time) bool {
		items, err := repo.ListTerminalEgressToReconcile(ctx, now, 200)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, i := range items {
			if i.SessionID == e.session {
				n++
			}
		}
		if n > 1 {
			t.Fatalf("session listed %d times", n)
		}
		return n == 1
	}
	soon, later := time.Now(), time.Now().Add(time.Minute) // stream_sessions.updated_at is trigger-managed
	if has(later) {
		t.Fatal("a preparing session was listed")
	}
	e.exec(`UPDATE stream_sessions SET status = 'ended', updated_at = now() WHERE id = $1`, e.session)
	if has(soon) {
		t.Fatal("a session that ended just now was listed (inline cleanup may still be running)")
	}
	if !has(later) {
		t.Fatal("an ended session with started egress was not listed")
	}
	if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, "x"); err != nil {
		t.Fatal(err)
	}
	if has(soon.Add(20 * time.Second)) {
		t.Fatal("a session inside its backoff window was listed (tight loop)")
	}
	e.exec(`UPDATE session_egress_ledger SET next_attempt_at = now() - interval '1 second' WHERE stream_session_id = $1`, e.session)
	if !has(later) {
		t.Fatal("a due pending session was not listed")
	}
	if err := repo.MarkEgressStopped(ctx, e.tenant, e.session); err != nil {
		t.Fatal(err)
	}
	if has(later) {
		t.Fatal("a stopped session was listed")
	}
}

type pgEngine struct {
	mu     sync.Mutex
	active map[string]bool
}

func (g *pgEngine) add(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active[id] = true
}

func (g *pgEngine) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.active)
}

func (g *pgEngine) StopActiveEgress(context.Context, string, string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.active)
	return nil
}

func (g *pgEngine) TerminateSession(ctx context.Context, t, s string) error {
	return g.StopActiveEgress(ctx, t, s)
}

type nopPublisher struct{}

func (nopPublisher) PublishSessionEvent(context.Context, domain.StreamLifecycleEvent) error {
	return nil
}

// Review 2 F3 on the REAL PostgreSQL lock (pg_advisory_lock honours its context): the request that
// cancels a session ends while an egress start still holds the lock. The cleanup waits on its own
// context, so the egress is stopped and the call succeeds. With the request context for the lock
// wait (the earlier design) the stop was skipped and the egress leaked.
func TestCancelWithEndedRequestContextStillStopsEgressUnderRealLock(t *testing.T) {
	e := newP0Env(t, roleOwner)
	repo, _ := smallPoolRepo(t, 4)
	engine := &pgEngine{active: map[string]bool{}}
	uc := usecase.NewStreamUsecase(repo, nopPublisher{}, engine, usecase.Options{})

	holding, release := make(chan struct{}), make(chan struct{})
	started := make(chan error, 1)
	go func() { // an egress start: records the egress and starts it under the lock
		_, err := repo.WithEgressStartLock(context.Background(), e.tenant, e.session, func() (*domain.LiveKitEgressInfo, error) {
			engine.add("EG_1")
			if err := repo.RecordEgressStarted(context.Background(), e.tenant, e.session, "EG_1"); err != nil {
				return nil, err
			}
			close(holding)
			<-release
			return &domain.LiveKitEgressInfo{}, nil
		})
		started <- err
	}()
	<-holding

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := uc.CancelSession(ctx, e.tenant, e.session, e.user, domain.TransitionRequest{})
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var status string
		if err := e.db.QueryRow(context.Background(), `SELECT status FROM stream_sessions WHERE id = $1`, e.session).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "canceled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancel never committed")
		}
	}
	cancel() // the client is gone while the start still holds the lock
	time.Sleep(300 * time.Millisecond)
	close(release)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancel = %v, want success", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not finish")
	}
	if engine.count() != 0 {
		t.Fatal("egress outlived the canceled session")
	}
	if ids, _ := repo.ActiveEgressRecords(context.Background(), e.tenant, e.session); len(ids) != 0 {
		t.Fatalf("ledger still lists %v", ids)
	}
}
