package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	"github.com/twitchtv/twirp"
)

const runtimeRoom = "ai-runtime-room-1"

type fixedRoomResolver struct{ room string }

func (r fixedRoomResolver) ResolveRoomName(context.Context, string, string) (string, error) {
	return r.room, nil
}

// raceEnvInRuntimeRoom is a session whose egress is composed in the AI runtime room (the resolver
// answered at start time). Afterwards the stream engine, like the real resolver once the runtime
// is stopped or failed, only knows the DEFAULT room (egressWorld.StopActiveEgress).
func raceEnvInRuntimeRoom(t *testing.T, status domain.StreamStatus) *raceEnv {
	t.Helper()
	e := newRaceEnv(t, status)
	e.lk = NewLiveKitRuntimeUsecase(e.repo, e.world, LiveKitRuntimeOptions{
		Clock: fixedClock{now: e.now}, AllowDirectOutputSecrets: true, RoomResolver: fixedRoomResolver{room: runtimeRoom},
	}).(*liveKitRuntimeUsecase)
	return e
}

// Final-heads review 4: the AI runtime is stopped, so the resolver falls back to the default room.
// A first stop failed; the retry (reconciler, at least 30 s later) must still find the egress in the
// room it was STARTED in, which the ledger stores. Before the fix the retry listed the default room,
// found nothing, and the 60 s settle rule closed the row while the egress kept running.
func TestRetriedStopFindsEgressInTheStoredRoomAfterTheRuntimeStopped(t *testing.T) {
	e := raceEnvInRuntimeRoom(t, domain.StatusReady)
	if _, err := e.startEgress(); err != nil {
		t.Fatal(err)
	}
	if got := e.world.roomOf("EG_test"); got != runtimeRoom {
		t.Fatalf("egress started in %q, want the runtime room", got)
	}
	e.world.setStopErr(errBoom) // first stop fails
	if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	if len(e.world.activeIDs()) != 1 || e.repo.ledgerState(e.sess.TenantID, e.sess.ID) != "stop_pending" {
		t.Fatalf("active=%v ledger=%q, want a running egress marked stop_pending", e.world.activeIDs(), e.repo.ledgerState(e.sess.TenantID, e.sess.ID))
	}
	// The retry, 30+ s later, after the AI runtime is stopped (resolver: default room only).
	old := egressSettle
	defer func() { egressSettle = old }()
	egressSettle = 0 // even with no settle delay a row must not close on a listing of the wrong room
	e.world.setStopErr(nil)
	if n, err := e.reconcileAt(time.Now().Add(24 * time.Hour)); err != nil || n != 1 {
		t.Fatalf("reconcile = %d %v", n, err)
	}
	if ids := e.world.activeIDs(); len(ids) != 0 {
		t.Fatalf("egress in the runtime room survived the retried cleanup: %v", ids)
	}
	if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "stopped" {
		t.Fatalf("ledger = %q after the stop", got)
	}
}

// A row written before the room was stored cannot be listed by a known room. An empty listing of
// the resolved (default) room is INCONCLUSIVE: the row never settles and stays open, even with no
// settle delay and a long-terminal session; it closes only when egress is actually found and stopped.
func TestRowWithoutStoredRoomNeverSettlesOnAnEmptyListing(t *testing.T) {
	old := egressSettle
	defer func() { egressSettle = old }()
	egressSettle = 0
	e := newRaceEnv(t, domain.StatusReady)
	e.world.mu.Lock()
	e.world.active["EG_old"] = true
	e.world.rooms["EG_old"] = runtimeRoom // really running in a room nobody can resolve any more
	e.world.mu.Unlock()
	if err := e.repo.RecordEgressStarted(context.Background(), e.sess.TenantID, e.sess.ID, "EG_old", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 { // several reconcile rounds, far in the future
		_, _ = e.reconcileAt(time.Now().Add(time.Duration(i+1) * 48 * time.Hour))
		if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got == "stopped" {
			t.Fatalf("round %d: a row without a stored room was closed by an empty listing", i)
		}
	}
	if len(e.world.activeIDs()) != 1 {
		t.Fatal("setup: the egress should still be running in the unresolvable room")
	}
	// An operator who finds and stops it by hand closes the row via the same path: once the default
	// room lists it, it is stopped and the row closes.
	e.world.mu.Lock()
	e.world.rooms["EG_old"] = defaultRoom
	e.world.mu.Unlock()
	if n, err := e.reconcileAt(time.Now().Add(10 * 48 * time.Hour)); err != nil || n != 1 || len(e.world.activeIDs()) != 0 {
		t.Fatalf("reconcile = %d %v active=%v", n, err, e.world.activeIDs())
	}
}

// New rows must carry the room: an unknown room is refused before LiveKit is called.
func TestEgressStartRecordsTheRoomOnIntentAndRealRow(t *testing.T) {
	e := raceEnvInRuntimeRoom(t, domain.StatusReady)
	if _, err := e.startEgress(); err != nil {
		t.Fatal(err)
	}
	recs, _ := e.repo.ActiveEgressRecords(context.Background(), e.sess.TenantID, e.sess.ID)
	if len(recs) != 1 || recs[0].EgressID != "EG_test" || recs[0].RoomName != runtimeRoom {
		t.Fatalf("records = %+v, want the real row in %q (the resolved intent is closed)", recs, runtimeRoom)
	}
	rows := e.repo.allRows()
	for k, row := range rows {
		if row.room != runtimeRoom {
			t.Fatalf("row %s has room %q, want %q on the intent as well", k, row.room, runtimeRoom)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want the resolved intent and the real row", len(rows))
	}
}

// A start that fails with a DEFINITE LiveKit rejection resolves its intent row at once; an ambiguous
// outcome (unavailable, lost response) leaves it for the settle rule.
func TestDefiniteStartFailureResolvesTheIntentAmbiguousOneDoesNot(t *testing.T) {
	t.Run("definite", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		e.world.rejectStart = twirp.NewError(twirp.InvalidArgument, "bad layout")
		if _, err := e.startEgress(); err == nil {
			t.Fatal("start succeeded")
		}
		if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "stopped" {
			t.Fatalf("ledger = %q, a definite rejection must resolve the intent", got)
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		e.world.rejectStart = twirp.NewError(twirp.Unavailable, "connection reset")
		if _, err := e.startEgress(); err == nil {
			t.Fatal("start succeeded")
		}
		if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "starting" {
			t.Fatalf("ledger = %q, an ambiguous outcome must keep the intent open", got)
		}
	})
}

var _ = liventoLiveKit.ErrEgressStartFailed
