package usecase

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Static guard for the choke point: every use-case function that commits a session transition or a
// scheduler claim must call afterTerminalCommit / terminateRuntime / cleanupEgress, so a new terminal
// path cannot be added without the egress cleanup. The call must come after the commit in source
// order; that it is reachable and effective is shown by TestEveryTerminalPathRunsTheEgressCleanup,
// which drives every entry point (this scan alone cannot see dead code).
func TestTerminalTransitionCallSitesUseTheCleanupChokePoint(t *testing.T) {
	committers := map[string]bool{
		"TransitionSession": true, "TransitionWithRuntimeReadiness": true,
		"ClaimSessionsForEnding": true, "ClaimStalePreparingSessions": true, "ClaimStaleReadySessions": true, "ClaimStaleEndingSessions": true,
	}
	cleanup := map[string]bool{"afterTerminalCommit": true, "terminateRuntime": true, "cleanupEgress": true}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			commits, firstCommit, lastCleanup := "", token.NoPos, token.NoPos
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if committers[sel.Sel.Name] && (firstCommit == token.NoPos || call.Pos() < firstCommit) {
							commits, firstCommit = sel.Sel.Name, call.Pos()
						}
						if cleanup[sel.Sel.Name] && call.Pos() > lastCleanup {
							lastCleanup = call.Pos()
						}
					}
				}
				return true
			})
			if commits != "" {
				checked++
				// The cleanup must follow the commit in source order (a call before the commit, or
				// none, would not clean up what the commit made terminal).
				if lastCleanup == token.NoPos || lastCleanup < firstCommit {
					t.Errorf("%s (%s) commits a session transition via %s without the egress cleanup choke point after it", fn.Name.Name, entry.Name(), commits)
				}
			}
		}
	}
	if checked < 5 {
		t.Fatalf("only %d committing functions found; the scan is broken", checked)
	}
}

// Review 2 F3: the request context ends (client disconnect, gateway timeout) while an egress start
// still holds the lock. The cleanup uses its own context for the lock wait and the stop, so the
// transition still stops the egress and returns success. The lock in this fake honours ctx like
// pg_advisory_lock does.
func TestCancelledRequestContextCannotSkipTheEgressStop(t *testing.T) {
	e := newRaceEnv(t, domain.StatusReady)
	cancelErr := make(chan error, 1)
	e.lk.afterStartRecheck = func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			_, err := e.st.CancelSession(ctx, e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
			cancelErr <- err
		}()
		for d := time.Now().Add(3 * time.Second); time.Now().Before(d) && e.status() != domain.StatusCanceled; time.Sleep(5 * time.Millisecond) {
		}
		cancel() // client disconnect while the start is still in flight
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := e.startEgress(); err != nil {
		t.Fatal(err)
	}
	if err := <-cancelErr; err != nil {
		t.Fatalf("cancel = %v, want success: the commit stands and cleanup is decoupled", err)
	}
	if ids := e.world.activeIDs(); len(ids) != 0 {
		t.Fatalf("egress outlived the canceled session: %v", ids)
	}
}

// Review 2 F2/F4: a failed stop never fails the committed transition; it is recorded stop_pending
// and the reconciler (scheduler tick) stops the egress later, with backoff and without a tight loop.
func TestFailedStopIsRecordedAndReconciledWithBackoff(t *testing.T) {
	for _, path := range []string{"cancel", "sweeper"} {
		t.Run(path, func(t *testing.T) {
			status := domain.StatusReady
			if path == "sweeper" {
				status = domain.StatusPreparing
			}
			e := newRaceEnv(t, status)
			if _, err := e.startEgress(); err != nil {
				t.Fatal(err)
			}
			e.world.setStopErr(errors.New("livekit unavailable"))
			if path == "cancel" {
				s, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
				if err != nil || s.Status != domain.StatusCanceled {
					t.Fatalf("cancel = %v %v, a failed stop must not fail the committed transition", s, err)
				}
			} else {
				e.setSession(domain.StatusPreparing, time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC))
				got, err := e.st.FailStalePreparingSessions(context.Background(), time.Minute, 10)
				if err != nil || len(got) != 1 {
					t.Fatalf("sweeper = %v %v", got, err)
				}
			}
			if len(e.world.activeIDs()) == 0 || e.repo.ledgerState(e.sess.TenantID, e.sess.ID) != "stop_pending" {
				t.Fatalf("active=%v ledger=%q, want a leftover egress marked stop_pending", e.world.activeIDs(), e.repo.ledgerState(e.sess.TenantID, e.sess.ID))
			}
			future := time.Now().Add(24 * time.Hour)
			// Still failing: retried, still pending, not lost.
			before := e.world.stopAttempt.Load()
			if n, _ := e.reconcileAt(future); n != 0 || e.world.stopAttempt.Load() == before {
				t.Fatalf("reconciler did not retry the failing stop (stopped=%d)", n)
			}
			// Backoff: a tick right after the failed retry does not hammer LiveKit again.
			attempts := e.world.stopAttempt.Load()
			_, _ = e.reconcileAt(time.Now())
			if e.world.stopAttempt.Load() != attempts {
				t.Fatal("reconciler retried again inside its backoff window (tight loop)")
			}
			// LiveKit recovers: the next due tick stops it and clears the marker.
			e.world.setStopErr(nil)
			if n, err := e.reconcileAt(future.Add(24 * time.Hour)); err != nil || n != 1 {
				t.Fatalf("reconcile = %d %v, want 1", n, err)
			}
			if ids := e.world.activeIDs(); len(ids) != 0 || e.repo.ledgerState(e.sess.TenantID, e.sess.ID) != "stopped" {
				t.Fatalf("egress %v ledger %q after reconcile", ids, e.repo.ledgerState(e.sess.TenantID, e.sess.ID))
			}
			if n, _ := e.reconcileAt(future.Add(48 * time.Hour)); n != 0 {
				t.Fatalf("a stopped session was reconciled again (%d)", n)
			}
		})
	}
}

// A terminal session whose inline cleanup never ran (crash between commit and stop) still carries
// its started record; the reconciler stops it.
func TestReconcilerStopsEgressOfTerminalSessionAfterCrash(t *testing.T) {
	e := newRaceEnv(t, domain.StatusLive)
	if _, err := e.startEgress(); err != nil {
		t.Fatal(err)
	}
	e.setSession(domain.StatusEnded, e.now) // committed, process died before the cleanup
	if len(e.world.activeIDs()) == 0 {
		t.Fatal("setup: no egress")
	}
	if n, err := e.reconcileAt(time.Now().Add(time.Hour)); err != nil || n != 1 || len(e.world.activeIDs()) != 0 {
		t.Fatalf("reconcile = %d %v active=%v", n, err, e.world.activeIDs())
	}
}

// Sessions that never had an egress cost no lock and no LiveKit call, and a LiveKit outage cannot
// turn their lifecycle calls into errors.
func TestSessionWithoutEgressSkipsTheCleanupCheaply(t *testing.T) {
	e := newRaceEnv(t, domain.StatusReady)
	e.world.setStopErr(errors.New("livekit unavailable"))
	if _, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	if e.repo.lockCalls.Load() != 0 || e.world.stopActive.Load() != 0 {
		t.Fatalf("lock calls=%d StopActiveEgress calls=%d, want none", e.repo.lockCalls.Load(), e.world.stopActive.Load())
	}
}

// A compensating stop that fails is reported with the egress id, recorded stop_pending for the
// reconciler, and a hung stop is bounded by its own deadline.
func TestCompensatingEgressStopFailureIsSurfacedRecordedAndBounded(t *testing.T) {
	endSession := func(e *raceEnv) {
		e.world.onStart = func() { e.setSession(domain.StatusEnded, e.now) }
	}
	t.Run("error", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusLive)
		endSession(e)
		e.world.setStopErr(errors.New("livekit unavailable"))
		_, err := e.startEgress()
		if !errors.Is(err, domain.ErrEgressStopFailed) || !strings.Contains(err.Error(), "EG_test") {
			t.Fatalf("err = %v, want ErrEgressStopFailed naming EG_test", err)
		}
		if got := e.repo.ledgerState(e.sess.TenantID, e.sess.ID); got != "stop_pending" {
			t.Fatalf("ledger = %q, want stop_pending for the reconciler", got)
		}
	})
	t.Run("hung_stop_is_bounded", func(t *testing.T) {
		old := egressStopTimeout
		egressStopTimeout = 150 * time.Millisecond
		defer func() { egressStopTimeout = old }()
		e := newRaceEnv(t, domain.StatusLive)
		endSession(e)
		e.world.hangStop = true
		start := time.Now()
		_, err := e.startEgress()
		if !errors.Is(err, domain.ErrEgressStopFailed) || time.Since(start) > 3*time.Second {
			t.Fatalf("err = %v after %s, want a bounded ErrEgressStopFailed", err, time.Since(start))
		}
	})
	t.Run("session_ended_stop_ok", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusLive)
		endSession(e)
		if _, err := e.startEgress(); !errors.Is(err, domain.ErrInvalidStatusTransition) {
			t.Fatalf("err = %v", err)
		}
		if ids := e.world.activeIDs(); len(ids) != 0 {
			t.Fatalf("egress left: %v", ids)
		}
	})
}
