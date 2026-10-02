package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Final-heads review 3 F1: an egress exists in LiveKit but its id was never recorded (crash between
// the LiveKit start and the ledger write). The intent row written BEFORE the start makes the cleanup
// and the reconciler look for it.
func TestEgressWithOnlyAnIntentRowIsFoundAndStopped(t *testing.T) {
	setup := func(t *testing.T) *raceEnv {
		e := newRaceEnv(t, domain.StatusReady)
		if err := e.repo.RecordEgressIntent(context.Background(), e.sess.TenantID, e.sess.ID, "crashed-start", defaultRoom); err != nil {
			t.Fatal(err)
		}
		e.world.mu.Lock()
		e.world.active["EG_orphan"] = true // created by LiveKit, id never recorded
		e.world.mu.Unlock()
		return e
	}
	t.Run("cancel_cleanup", func(t *testing.T) {
		e := setup(t)
		if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
			t.Fatal(err)
		}
		if ids := e.world.activeIDs(); len(ids) != 0 {
			t.Fatalf("egress outlived the canceled session: %v", ids)
		}
	})
	t.Run("reconciler_after_crash", func(t *testing.T) {
		e := setup(t)
		e.setSession(domain.StatusCanceled, e.now) // committed, process died before the cleanup
		if n, err := e.reconcileAt(time.Now().Add(time.Hour)); err != nil || n != 1 || len(e.world.activeIDs()) != 0 {
			t.Fatalf("reconcile = %d %v active=%v", n, err, e.world.activeIDs())
		}
	})
}

// A LiveKit start whose response is lost (the egress exists, the call errors, the recovery listing
// does not see it): the intent row stays, and the session's end finds and stops the egress.
func TestLostStartResponseLeavesAnIntentThatCleanupResolves(t *testing.T) {
	e := newRaceEnv(t, domain.StatusReady)
	e.world.loseResponse = true
	if _, err := e.startEgress(); err == nil {
		t.Fatal("start unexpectedly succeeded")
	}
	if len(e.world.activeIDs()) != 1 || e.repo.ledgerState(e.sess.TenantID, e.sess.ID) != "starting" {
		t.Fatalf("active=%v ledger=%q, want a live egress behind a starting intent", e.world.activeIDs(), e.repo.ledgerState(e.sess.TenantID, e.sess.ID))
	}
	if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	if ids := e.world.activeIDs(); len(ids) != 0 {
		t.Fatalf("egress with a lost start response outlived the session: %v", ids)
	}
}

// Every ledger write failure is fatal: no LiveKit call without an intent; a real-row failure after a
// successful LiveKit start stops that egress and fails the call; reuse fails without a row.
func TestLedgerWriteFailuresAreFatalOnEveryStartPath(t *testing.T) {
	t.Run("intent_failure_never_calls_livekit", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		e.repo.failIntent.Store(true)
		if _, err := e.startEgress(); err == nil {
			t.Fatal("start succeeded without an intent row")
		}
		if e.world.startCalls != 0 {
			t.Fatalf("LiveKit was called %d times without an intent", e.world.startCalls)
		}
	})
	t.Run("record_failure_stops_the_new_egress", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		e.repo.failRecord.Store(true)
		if _, err := e.startEgress(); err == nil {
			t.Fatal("start succeeded although the row could not be written")
		}
		if ids := e.world.activeIDs(); len(ids) != 0 {
			t.Fatalf("egress left running without a row: %v", ids)
		}
	})
	t.Run("recovery_record_failure_stops_the_recovered_egress", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		e.world.loseResponse = true
		e.world.listAfterStart = []*lkproto.EgressInfo{compatibleStreamEgress("EG_recovered")}
		e.world.mu.Lock()
		e.world.active["EG_recovered"] = true
		e.world.mu.Unlock()
		e.repo.failRecord.Store(true)
		if _, err := e.startEgress(); err == nil {
			t.Fatal("recovery succeeded although the row could not be written")
		}
		for _, id := range e.world.activeIDs() {
			if id == "EG_recovered" {
				t.Fatal("recovered egress left running without a row")
			}
		}
	})
	t.Run("reuse_record_failure_fails_the_call", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		e.world.listItems = []*lkproto.EgressInfo{compatibleStreamEgress("EG_existing")}
		e.repo.failRecord.Store(true)
		_, err := e.startEgress()
		if err == nil || e.world.startCalls != 0 {
			t.Fatalf("reuse err=%v startCalls=%d, want an error from the failed ledger write and no new start", err, e.world.startCalls)
		}
	})
}

// One empty LiveKit listing proves nothing (eventual consistency, a lost start response): rows
// close only when the session is terminal AND older than the settle delay.
func TestEmptyListingClosesRowsOnlyAfterTheSettleDelay(t *testing.T) {
	old := egressSettle
	defer func() { egressSettle = old }()
	egressSettle = time.Hour
	e := newRaceEnv(t, domain.StatusReady)
	if err := e.repo.RecordEgressIntent(context.Background(), e.sess.TenantID, e.sess.ID, "k", defaultRoom); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "starting" {
		t.Fatalf("ledger = %q: an empty listing closed the intent before the settle delay", got)
	}
	egressSettle = 0
	if n, err := e.reconcileAt(time.Now().Add(48 * time.Hour)); err != nil || n != 1 {
		t.Fatalf("reconcile = %d %v", n, err)
	}
	if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "stopped" {
		t.Fatalf("ledger = %q, want stopped once the session is terminal and the settle delay passed", got)
	}
}

// Review 3 F3: a sweeper tick is bounded by its budget even when LiveKit hangs on the stop.
func TestSweeperTickIsBoundedByHungStop(t *testing.T) {
	old := egressStopTimeout
	egressStopTimeout = 2 * time.Second
	defer func() { egressStopTimeout = old }()
	e := newRaceEnv(t, domain.StatusPreparing)
	if _, err := e.startEgress(); err != nil {
		t.Fatal(err)
	}
	e.world.hangStop = true
	e.setSession(domain.StatusPreparing, time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := e.st.FailStalePreparingSessions(ctx, time.Minute, 10); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("sweeper returned after %s with a 200ms tick budget: stalled behind the hung stop", d)
	}
	if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "stop_pending" {
		t.Fatalf("ledger = %q, the skipped stop must be left to the reconciler as stop_pending", got)
	}
	// The reconciler, with its own budget, picks it up once LiveKit answers again.
	e.world.hangStop = false
	if n, err := e.reconcileAt(time.Now().Add(24 * time.Hour)); err != nil || n != 1 || len(e.world.activeIDs()) != 0 {
		t.Fatalf("reconcile = %d %v active=%v", n, err, e.world.activeIDs())
	}
}

var _ = errors.New

// compatibleStreamEgress is an active room-composite egress that startEgress will reuse or recover.
func compatibleStreamEgress(id string) *lkproto.EgressInfo {
	return &lkproto.EgressInfo{
		EgressId: id, Status: lkproto.EgressStatus_EGRESS_ACTIVE,
		Request: &lkproto.EgressInfo_RoomComposite{RoomComposite: &lkproto.RoomCompositeEgressRequest{
			StreamOutputs: []*lkproto.StreamOutput{{Urls: []string{"rtmps://tiktok/live/key"}}},
		}},
	}
}
