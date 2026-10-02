package repository

import (
	"context"
	"github.com/livento/livento/pkg/safeerr"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
)

// ledgerTx runs fn on the OWNER pool in a transaction with the tenant of e set (the table is FORCEd).
func (e *p0Env) ledgerTx(fn func(tx pgx.Tx) error) error {
	tx, err := e.db.Begin(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(e.t.Context(), `SELECT set_config('app.current_tenant', $1, true)`, e.tenant); err != nil {
		e.t.Fatal(err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(e.t.Context())
}

// Durable egress ledger (migration 000046) on real PostgreSQL, as the table owner and as a
// non-owner role: intent, real row, stop_pending with backoff, settle rule, stopped.
func TestEgressLedgerIntentPendingBackoffSettleAndStopped(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		repo := &postgresStreamRepo{db: e.app}
		if ids, err := repo.ActiveEgressRecords(ctx, e.tenant, e.session); err != nil || len(ids) != 0 {
			t.Fatalf("fresh session: %v %v", ids, err)
		}
		// The intent row exists before LiveKit is called; the real row replaces it.
		if err := repo.RecordEgressIntent(ctx, e.tenant, e.session, "k1", "room-a"); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 1 || ids[0].EgressID != "pending:k1" || ids[0].RoomName != "room-a" {
			t.Fatalf("active after intent = %v", ids)
		}
		for range 2 { // idempotent
			if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_1", "room-a"); err != nil {
				t.Fatal(err)
			}
		}
		if err := repo.ResolveEgressIntent(ctx, e.tenant, e.session, "k1"); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 1 || ids[0].EgressID != "EG_1" || ids[0].RoomName != "room-a" {
			t.Fatalf("active = %v", ids)
		}
		// An error text with invalid UTF-8 must not make the update fail.
		if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, "livekit unavailable \xe2\x82"); err != nil {
			t.Fatal(err)
		}
		var state string
		var attempts int
		var seconds float64
		read := func() {
			if err := e.ledgerTx(func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT state, attempts, extract(epoch FROM next_attempt_at - now())
					FROM session_egress_ledger WHERE stream_session_id = $1 AND egress_id = 'EG_1'`, e.session).Scan(&state, &attempts, &seconds)
			}); err != nil {
				t.Fatal(err)
			}
		}
		read()
		if state != "stop_pending" || attempts != 1 || seconds < 20 || seconds > 40 {
			t.Fatalf("pending row: state=%s attempts=%d next in %.0fs, want stop_pending/1/~30s", state, attempts, seconds)
		}
		if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, "again"); err != nil {
			t.Fatal(err)
		}
		if read(); seconds < 50 {
			t.Fatalf("second failure backs off %.0fs, want ~60s", seconds)
		}
		// Settle: an empty listing must not close a young row, nor any row of a live session.
		if err := repo.SettleEgressRecords(ctx, e.tenant, e.session, "room-a", time.Hour); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 1 {
			t.Fatalf("settle closed a row of a live session: %v", ids)
		}
		e.exec(`UPDATE stream_sessions SET status = 'ended' WHERE id = $1`, e.session)
		if err := repo.SettleEgressRecords(ctx, e.tenant, e.session, "room-a", time.Hour); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 1 {
			t.Fatalf("settle closed a terminal session's row younger than the settle delay: %v", ids)
		}
		if err := repo.SettleEgressRecords(ctx, e.tenant, e.session, "room-a", 0); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 0 {
			t.Fatalf("settle did not close a terminal session's old row: %v", ids)
		}
		if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_2", "room-a"); err != nil {
			t.Fatal(err)
		}
		if err := repo.MarkEgressStopped(ctx, e.tenant, e.session, "room-a"); err != nil {
			t.Fatal(err)
		}
		if ids, _ := repo.ActiveEgressRecords(ctx, e.tenant, e.session); len(ids) != 0 {
			t.Fatalf("stopped egress still active: %v", ids)
		}
	})
}

// The reconciler's cross-tenant query is the definer function p0_egress_due_v1: terminal sessions
// only, past the 10 s grace, due rows only, one item per session, database time; it works for the
// owner and for a non-owner role that was granted EXECUTE.
func TestEgressDueFunctionListsOnlyDueTerminalSessionsForBothRoles(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		repo := &postgresStreamRepo{db: e.app}
		for _, id := range []string{"EG_1", "EG_2"} {
			if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, id, "room-a"); err != nil {
				t.Fatal(err)
			}
		}
		has := func() bool {
			items, err := repo.ListTerminalEgressToReconcile(ctx, time.Time{}, 200)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, i := range items {
				if i.SessionID == e.session && i.TenantID == e.tenant {
					n++
				}
			}
			if n > 1 {
				t.Fatalf("session listed %d times", n)
			}
			return n == 1
		}
		if has() {
			t.Fatal("a preparing session was listed")
		}
		e.exec(`ALTER TABLE stream_sessions DISABLE TRIGGER USER`) // updated_at is trigger-managed
		defer e.exec(`ALTER TABLE stream_sessions ENABLE TRIGGER USER`)
		e.exec(`UPDATE stream_sessions SET status = 'ended', updated_at = now() WHERE id = $1`, e.session)
		if has() {
			t.Fatal("a session that ended just now was listed (inline cleanup may still be running)")
		}
		e.exec(`UPDATE stream_sessions SET updated_at = now() - interval '1 minute' WHERE id = $1`, e.session)
		if !has() {
			t.Fatal("an ended session with started egress was not listed")
		}
		if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, "x"); err != nil {
			t.Fatal(err)
		}
		if has() {
			t.Fatal("a session inside its backoff window was listed (tight loop)")
		}
		if err := e.ledgerTx(func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE session_egress_ledger SET next_attempt_at = now() - interval '1 second' WHERE stream_session_id = $1`, e.session)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !has() {
			t.Fatal("a due pending session was not listed")
		}
		if err := repo.MarkEgressStopped(ctx, e.tenant, e.session, "room-a"); err != nil {
			t.Fatal(err)
		}
		if has() {
			t.Fatal("a stopped session was listed")
		}
	})
}

// Review 3 F2: the ledger is as tenant-isolated as every other table of the migration. A role that
// holds the documented grants cannot read or change another tenant's rows with no tenant, a wrong
// tenant, or the old scan setting; it cannot assume the scanner role; the cross-tenant reconciler
// list works only through the function, which needs EXECUTE.
func TestEgressLedgerTenantIsolationForBothRoles(t *testing.T) {
	forEachRole(t, func(t *testing.T, a *p0Env) {
		b := newP0Env(t, a.mode)
		ctx := context.Background()
		for _, e := range []*p0Env{a, b} {
			if err := (&postgresStreamRepo{db: e.app}).RecordEgressStarted(ctx, e.tenant, e.session, "EG_"+e.tenant[:8], "room-a"); err != nil {
				t.Fatal(err)
			}
		}
		for _, settings := range []map[string]string{
			{"app.current_tenant": a.tenant},
			nil,
			{"app.current_tenant": ""},
			{"app.p0_media_scan": "on"},
			{"app.p0_media_scan": "on", "app.current_tenant": a.tenant},
		} {
			own, foreign := a.scopedCounts("session_egress_ledger", a.tenant, settings)
			wantOwn := 0
			if settings["app.current_tenant"] == a.tenant {
				wantOwn = 1
			}
			if foreign != 0 || own != wantOwn {
				t.Fatalf("settings %v: own=%d foreign=%d, want %d and 0", settings, own, foreign, wantOwn)
			}
		}
		// A write under A's tenant cannot touch B's rows (0 rows affected, not an error).
		tx, err := a.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, a.tenant); err != nil {
			t.Fatal(err)
		}
		tag, err := tx.Exec(ctx, `UPDATE session_egress_ledger SET state = 'stopped' WHERE tenant_id = $1`, b.tenant)
		if err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("cross-tenant update: rows=%d err=%v", tag.RowsAffected(), err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO session_egress_ledger (tenant_id, stream_session_id, egress_id) VALUES ($1, $2, 'forged')`, b.tenant, b.session); err == nil {
			t.Fatal("inserted a row for another tenant")
		}
		_ = tx.Rollback(ctx)
		// Nobody can assume the scanner role, and the due-list function needs EXECUTE.
		var scanner string
		if err := a.db.QueryRow(ctx, `SELECT proowner::regrole::text FROM pg_proc WHERE proname = 'p0_egress_due_v1'`).Scan(&scanner); err != nil {
			t.Fatal(err)
		}
		if _, err := a.app.Exec(ctx, `SET ROLE `+scanner); err == nil {
			t.Fatalf("SET ROLE %s succeeded", scanner)
		}
		a.exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'p010_noexec') THEN CREATE ROLE p010_noexec NOLOGIN; END IF; END $$;
			GRANT p010_noexec TO CURRENT_USER WITH SET TRUE`)
		conn, err := a.db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, `SET ROLE p010_noexec`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `SELECT * FROM p0_egress_due_v1(10)`); err == nil {
			t.Fatal("role without EXECUTE ran the due-list function")
		}
		_, _ = conn.Exec(ctx, `RESET ROLE`)
	})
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

func (g *pgEngine) StopActiveEgress(context.Context, string, string) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := len(g.active)
	clear(g.active)
	return n, nil
}

func (g *pgEngine) StopEgressInRoom(context.Context, string) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := len(g.active)
	clear(g.active)
	return n, nil
}

func (g *pgEngine) TerminateSession(ctx context.Context, t, s string) error {
	_, err := g.StopActiveEgress(ctx, t, s)
	return err
}

type nopPublisher struct{}

func (nopPublisher) PublishSessionEvent(context.Context, domain.StreamLifecycleEvent) error {
	return nil
}

// Review 2 F3 on the REAL PostgreSQL lock (pg_advisory_lock honours its context): the request that
// cancels a session ends while an egress start still holds the lock. The cleanup waits on its own
// context, so the egress is stopped and the call succeeds.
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
			if err := repo.RecordEgressStarted(context.Background(), e.tenant, e.session, "EG_1", "room-a"); err != nil {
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

// Final-heads review 4: a row is closed by an empty listing only of ITS OWN stored room. A listing of
// any other room, or of an unknown room (a row without a stored room), never closes it.
func TestEgressSettleNeverClosesRowsOfAnotherOrUnknownRoom(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		repo := &postgresStreamRepo{db: e.app}
		if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_known", "runtime-room"); err != nil {
			t.Fatal(err)
		}
		if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_old", ""); err != nil { // written before the column
			t.Fatal(err)
		}
		e.exec(`UPDATE stream_sessions SET status = 'ended' WHERE id = $1`, e.session)
		open := func() map[string]string {
			recs, err := repo.ActiveEgressRecords(ctx, e.tenant, e.session)
			if err != nil {
				t.Fatal(err)
			}
			m := map[string]string{}
			for _, r := range recs {
				m[r.EgressID] = r.RoomName
			}
			return m
		}
		// The old default-room fallback lists "default-room": it cannot close either row.
		if err := repo.SettleEgressRecords(ctx, e.tenant, e.session, "default-room", 0); err != nil {
			t.Fatal(err)
		}
		if err := repo.MarkEgressStopped(ctx, e.tenant, e.session, "default-room"); err != nil {
			t.Fatal(err)
		}
		if got := open(); len(got) != 2 {
			t.Fatalf("a listing of another room closed a row: %v", got)
		}
		// An empty listing of an UNKNOWN room never closes anything, even long after the session ended.
		if err := repo.SettleEgressRecords(ctx, e.tenant, e.session, "", 0); err != nil {
			t.Fatal(err)
		}
		if got := open(); len(got) != 2 {
			t.Fatalf("an unknown-room listing closed a row: %v", got)
		}
		// Its own stored room, empty, terminal and old enough: only that row closes.
		if err := repo.SettleEgressRecords(ctx, e.tenant, e.session, "runtime-room", 0); err != nil {
			t.Fatal(err)
		}
		if got := open(); len(got) != 1 || got["EG_old"] != "" {
			t.Fatalf("open rows after settling the stored room = %v, want only the row without a room", got)
		}
		// Seeing and stopping egress in the unknown room is the only thing that closes the old row.
		if err := repo.MarkEgressStopped(ctx, e.tenant, e.session, ""); err != nil {
			t.Fatal(err)
		}
		if got := open(); len(got) != 0 {
			t.Fatalf("rows left: %v", got)
		}
	})
}

// F1: whatever a caller passes, a destination URL or stream key never lands in last_error.
func TestEgressLedgerNeverStoresADestinationOrStreamKey(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		repo := &postgresStreamRepo{db: e.app}
		if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_1", "room-a"); err != nil {
			t.Fatal(err)
		}
		key := strings.Repeat("kq9z", 8) // built at run time: no key-shaped literal in the source
		raw := "stop failed rtmps://live-api-s.facebook.com:443/rtmp/" + key + "?s_bl=1&a=" + key
		if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, raw); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err := e.ledgerTx(func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT last_error FROM session_egress_ledger WHERE stream_session_id = $1 AND egress_id = 'EG_1'`, e.session).Scan(&stored)
		}); err != nil {
			t.Fatal(err)
		}
		if stored == "" || strings.Contains(stored, key) || strings.Contains(stored, "rtmps://") || strings.Contains(stored, "facebook.com") {
			t.Fatalf("last_error = %q", stored)
		}
	})
}

// G2: arbitrary strings can only ever be stored as a stable class.
func TestEgressLedgerStoresOnlyAFixedClassForAnyString(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		repo := &postgresStreamRepo{db: e.app}
		if err := repo.RecordEgressStarted(ctx, e.tenant, e.session, "EG_1", "room-a"); err != nil {
			t.Fatal(err)
		}
		for _, hostile := range safeerr.HostileStrings() {
			if err := repo.MarkEgressStopPending(ctx, e.tenant, e.session, hostile); err != nil {
				t.Fatalf("%q: %v", hostile, err)
			}
			var stored string
			if err := e.ledgerTx(func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT last_error FROM session_egress_ledger WHERE stream_session_id = $1 AND egress_id = 'EG_1'`, e.session).Scan(&stored)
			}); err != nil {
				t.Fatal(err)
			}
			if stored != "" && !safeerr.Classes[stored] {
				t.Fatalf("hostile %q stored as %q", hostile, stored)
			}
		}
	})
}
