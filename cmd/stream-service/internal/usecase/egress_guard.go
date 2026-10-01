package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// The egress guarantee: no egress outlives a terminal session.
//
//  1. A session that becomes ending, ended, canceled or failed goes through ONE function,
//     afterTerminalCommit, after its transition is committed (transition, readinessTransition and
//     the scheduler sweepers all call it; TestEveryTerminalPathRunsTheEgressCleanup enforces it).
//  2. The cleanup is best effort and decoupled from the request: it runs on its own context with its
//     own deadlines for the lock wait and for the stop, so a client disconnect cannot skip it. It
//     is skipped without touching PostgreSQL or LiveKit when the ledger shows no egress for the
//     session. A failure is logged, recorded as stop_pending in the ledger and never fails the
//     committed transition.
//  3. The egress start holds the same per-session lock for start plus a session re-check, so an
//     interleaved start either sees the new state and stops its own egress, or the cleanup waits for
//     it and then stops that egress.
//  4. ReconcileTerminalEgress (scheduler tick) retries what is still recorded for a terminal session
//     with backoff, which also covers a crash between the commit and the stop.

// egressStopTimeout bounds every egress stop, and egressLockWait the wait for the lock, on their own
// contexts, so a hung stop cannot hold a dedicated egress-lock connection (8 per replica) forever.
// Variables so tests can shorten them.
var (
	egressStopTimeout = 15 * time.Second
	egressLockWait    = 15 * time.Second
	ledgerWriteBound  = 5 * time.Second
)

// localEgressLocks is the process-local stand-in for the PostgreSQL egress lock (dev and tests).
var localEgressLocks keyedMutex

// withEgressLock runs fn under the per-session egress lock: the PostgreSQL advisory lock when the
// repository has one, otherwise a process-local mutex.
func withEgressLock(ctx context.Context, repo any, tenantID, sessionID string, fn func() error) error {
	if locker, ok := repo.(domain.SessionEgressLocker); ok {
		return locker.WithEgressLock(ctx, tenantID, sessionID, fn)
	}
	defer localEgressLocks.lock(tenantID + ":" + sessionID)()
	return fn()
}

func ledgerOf(repo any) domain.EgressLedger {
	l, _ := repo.(domain.EgressLedger)
	return l
}

func ledgerCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), ledgerWriteBound)
}

// ---- egress start side -------------------------------------------------------------------------

func (u *liveKitRuntimeUsecase) recordEgress(ctx context.Context, tenantID, sessionID, egressID string) error {
	l := ledgerOf(u.sessions)
	if l == nil {
		return nil
	}
	lctx, cancel := ledgerCtx(ctx)
	defer cancel()
	return l.RecordEgressStarted(lctx, tenantID, sessionID, egressID)
}

func (u *liveKitRuntimeUsecase) recordEgressBestEffort(ctx context.Context, tenantID, sessionID, egressID string) {
	if err := u.recordEgress(ctx, tenantID, sessionID, egressID); err != nil {
		slog.Error("egress ledger write failed", "tenant_id", tenantID, "session_id", sessionID, "egress_id", egressID, "error", err)
	}
}

// stopEgressBounded is the compensating stop of the start path: its own deadline, and a failure is
// returned with the egress id AND recorded stop_pending for the reconciler.
func (u *liveKitRuntimeUsecase) stopEgressBounded(ctx context.Context, tenantID, sessionID, egressID string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressStopTimeout)
	defer cancel()
	_, err := u.runtimeClient().StopEgress(sctx, egressID)
	if l := ledgerOf(u.sessions); l != nil {
		lctx, lcancel := ledgerCtx(ctx)
		defer lcancel()
		if err != nil {
			_ = l.MarkEgressStopPending(lctx, tenantID, sessionID, err.Error())
		} else {
			_ = l.MarkEgressStopped(lctx, tenantID, sessionID)
		}
	}
	if err != nil {
		slog.Error("compensating egress stop failed; the reconciler will retry", "tenant_id", tenantID, "session_id", sessionID, "egress_id", egressID, "error", err)
		return fmt.Errorf("%w: egress %s: %v", domain.ErrEgressStopFailed, egressID, err)
	}
	return nil
}

// ---- terminal side -----------------------------------------------------------------------------

// egressStopper is implemented by the LiveKit stream engine.
type egressStopper interface {
	StopActiveEgress(ctx context.Context, tenantID, sessionID string) error
}

// egressCleanupStatus reports whether entering status `to` triggers the egress cleanup.
func egressCleanupStatus(to domain.StreamStatus) bool {
	switch to {
	case domain.StatusEnding, domain.StatusEnded, domain.StatusCanceled, domain.StatusFailed:
		return true
	}
	return false
}

// afterTerminalCommit is the single choke point run after a session was committed as ending or
// terminal. It never fails the caller: errors are logged and recorded (see the guarantee above).
// terminateRuntime also closes the room (sweepers, emergency stop).
func (u *streamUsecase) afterTerminalCommit(ctx context.Context, tenantID, sessionID string, terminateRuntime bool) {
	_ = u.cleanupEgress(ctx, tenantID, sessionID, terminateRuntime)
}

// cleanupEgress stops the session's egress (and, with terminateRuntime, deletes the room) on its own
// context. It returns the error for callers that report it (emergency-stop metadata, reconciler).
func (u *streamUsecase) cleanupEgress(ctx context.Context, tenantID, sessionID string, terminateRuntime bool) error {
	if u.engine == nil {
		return nil
	}
	stopper, _ := u.engine.(egressStopper)
	if !terminateRuntime && stopper == nil {
		return nil
	}
	ledger := ledgerOf(u.repo)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressLockWait+egressStopTimeout)
	defer cancel()
	if !terminateRuntime && ledger != nil {
		// Cheap skip: no PostgreSQL lock connection, no LiveKit call for sessions with no egress.
		if ids, err := ledger.ActiveEgressRecords(cctx, tenantID, sessionID); err == nil && len(ids) == 0 {
			return nil
		}
	}
	err := withEgressLock(cctx, u.repo, tenantID, sessionID, func() error {
		sctx, scancel := context.WithTimeout(cctx, egressStopTimeout)
		defer scancel()
		if terminateRuntime {
			return u.engine.TerminateSession(sctx, tenantID, sessionID)
		}
		return stopper.StopActiveEgress(sctx, tenantID, sessionID)
	})
	if ledger != nil {
		lctx, lcancel := ledgerCtx(ctx)
		defer lcancel()
		if err != nil {
			_ = ledger.MarkEgressStopPending(lctx, tenantID, sessionID, err.Error())
		} else {
			_ = ledger.MarkEgressStopped(lctx, tenantID, sessionID)
		}
	}
	if err != nil {
		slog.Error("egress cleanup of an ended session failed; the reconciler will retry",
			"tenant_id", tenantID, "session_id", sessionID, "error", err)
		return fmt.Errorf("%w: session %s: %v", domain.ErrEgressStopFailed, sessionID, err)
	}
	return nil
}

// ReconcileTerminalEgress retries the egress stop of terminal sessions that still carry a non-stopped
// ledger record (stop_pending, or a started egress whose inline cleanup never ran). Bounded batch,
// oldest due first, exponential backoff per session after a failure, stops when ctx ends.
func (u *streamUsecase) ReconcileTerminalEgress(ctx context.Context, limit int) (int, error) {
	ledger := ledgerOf(u.repo)
	if ledger == nil || u.engine == nil {
		return 0, nil
	}
	items, err := ledger.ListTerminalEgressToReconcile(ctx, u.clock.Now(), u.schedulerBatchLimit(limit))
	if err != nil {
		return 0, err
	}
	stopped := 0
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		if err := u.cleanupEgress(ctx, item.TenantID, item.SessionID, false); err != nil {
			continue // logged and re-marked with backoff by cleanupEgress
		}
		stopped++
	}
	return stopped, nil
}
