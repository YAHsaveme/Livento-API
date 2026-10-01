package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// The egress guarantee: no egress outlives a terminal session.
//
//  1. The egress start writes an INTENT row (state starting) to the durable ledger BEFORE it calls
//     LiveKit, under the per-session egress lock, then replaces it by the real row. Every ledger
//     write failure is fatal on every path (a failed write after LiveKit started an egress stops that
//     egress and fails the call), so an egress cannot exist without a row: not after a crash, not
//     after a lost start response.
//  2. A session that becomes ending, ended, canceled or failed goes through ONE function,
//     afterTerminalCommit, after its transition is committed (transition, readinessTransition and the
//     scheduler sweepers all call it; TestTerminalTransitionCallSitesUseTheCleanupChokePoint and
//     TestEveryTerminalPathRunsTheEgressCleanup enforce it). The cleanup is best effort: it never fails
//     the committed transition, uses its own deadlines (a request context cannot skip it; scheduler
//     callers are bound by the tick's budget), is skipped without PostgreSQL or LiveKit work when the
//     ledger has no open row, and records a failure as stop_pending.
//  3. The egress start holds the same per-session lock for start plus a session re-check, so an
//     interleaved start either sees the new state and stops its own egress, or the cleanup waits for
//     it and then stops that egress.
//  4. ReconcileTerminalEgress (scheduler tick, own budget) retries open rows of terminal sessions with
//     backoff. A listing that finds no egress closes a row only when the session is terminal and the
//     row is older than egressSettle (a single empty listing proves nothing).

// Bounds. Variables so tests can shorten them.
var (
	egressStopTimeout = 10 * time.Second
	egressLockWait    = 5 * time.Second
	ledgerWriteBound  = 5 * time.Second
	egressSettle      = 60 * time.Second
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

func logLedger(op string, err error, tenantID, sessionID string) {
	if err != nil {
		slog.Error("egress ledger write failed", "op", op, "tenant_id", tenantID, "session_id", sessionID, "error", err)
	}
}

// ---- egress start side -------------------------------------------------------------------------

// recordIntent writes the intent row before LiveKit is called. Fatal on failure.
func (u *liveKitRuntimeUsecase) recordIntent(ctx context.Context, tenantID, sessionID string) (string, error) {
	l := ledgerOf(u.sessions)
	if l == nil {
		return "", nil
	}
	intent := uuid.NewString()
	lctx, cancel := ledgerCtx(ctx)
	defer cancel()
	if err := l.RecordEgressIntent(lctx, tenantID, sessionID, intent); err != nil {
		return "", fmt.Errorf("record egress intent: %w", err)
	}
	return intent, nil
}

func (u *liveKitRuntimeUsecase) resolveIntent(ctx context.Context, tenantID, sessionID, intent string) {
	if l := ledgerOf(u.sessions); l != nil && intent != "" {
		lctx, cancel := ledgerCtx(ctx)
		defer cancel()
		logLedger("resolve_intent", l.ResolveEgressIntent(lctx, tenantID, sessionID, intent), tenantID, sessionID)
	}
}

// recordEgress writes the real row. Fatal on failure (callers stop an egress they just created).
func (u *liveKitRuntimeUsecase) recordEgress(ctx context.Context, tenantID, sessionID, egressID string) error {
	l := ledgerOf(u.sessions)
	if l == nil {
		return nil
	}
	lctx, cancel := ledgerCtx(ctx)
	defer cancel()
	if err := l.RecordEgressStarted(lctx, tenantID, sessionID, egressID); err != nil {
		return fmt.Errorf("record egress %s: %w", egressID, err)
	}
	return nil
}

// recordOrStop records an egress this call just created (start or recovery); if the row cannot be
// written the egress is stopped and the call fails.
func (u *liveKitRuntimeUsecase) recordOrStop(ctx context.Context, tenantID, sessionID, egressID string) error {
	err := u.recordEgress(ctx, tenantID, sessionID, egressID)
	if err == nil {
		return nil
	}
	if stopErr := u.stopEgressBounded(ctx, tenantID, sessionID, egressID); stopErr != nil {
		return fmt.Errorf("%w; %v", stopErr, err)
	}
	return err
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
			logLedger("mark_pending", l.MarkEgressStopPending(lctx, tenantID, sessionID, err.Error()), tenantID, sessionID)
		} else {
			logLedger("mark_stopped", l.MarkEgressStopped(lctx, tenantID, sessionID), tenantID, sessionID)
		}
	}
	if err != nil {
		slog.Error("compensating egress stop failed; the reconciler will retry", "tenant_id", tenantID, "session_id", sessionID, "egress_id", egressID, "error", err)
		return fmt.Errorf("%w: egress %s: %v", domain.ErrEgressStopFailed, egressID, err)
	}
	return nil
}

// ---- terminal side -----------------------------------------------------------------------------

// egressStopper is implemented by the LiveKit stream engine. It returns how many egress it found.
type egressStopper interface {
	StopActiveEgress(ctx context.Context, tenantID, sessionID string) (int, error)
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
// terminateRuntime also closes the room (sweepers, emergency stop). bound=true (scheduler callers)
// makes the cleanup stop with ctx, i.e. within the tick's budget; request-driven callers use their
// own deadlines instead so a client disconnect cannot skip it.
func (u *streamUsecase) afterTerminalCommit(ctx context.Context, tenantID, sessionID string, terminateRuntime, bound bool) {
	_ = u.cleanupEgress(ctx, tenantID, sessionID, terminateRuntime, bound)
}

// cleanupEgress stops the session's egress (and, with terminateRuntime, deletes the room). It
// returns the error for callers that report it (emergency-stop metadata, reconciler).
func (u *streamUsecase) cleanupEgress(ctx context.Context, tenantID, sessionID string, terminateRuntime, bound bool) error {
	if u.engine == nil {
		return nil
	}
	stopper, _ := u.engine.(egressStopper)
	if !terminateRuntime && stopper == nil {
		return nil
	}
	base := context.WithoutCancel(ctx)
	if bound {
		base = ctx
	}
	cctx, cancel := context.WithTimeout(base, egressLockWait+egressStopTimeout)
	defer cancel()
	ledger := ledgerOf(u.repo)
	if !terminateRuntime && ledger != nil {
		// Cheap skip: no PostgreSQL lock connection, no LiveKit call without an open ledger row.
		if ids, err := ledger.ActiveEgressRecords(cctx, tenantID, sessionID); err == nil && len(ids) == 0 {
			return nil
		}
	}
	found := 0
	err := withEgressLock(cctx, u.repo, tenantID, sessionID, func() error {
		sctx, scancel := context.WithTimeout(cctx, egressStopTimeout)
		defer scancel()
		if terminateRuntime {
			found = 1 // closing the room ends its egress
			return u.engine.TerminateSession(sctx, tenantID, sessionID)
		}
		n, err := stopper.StopActiveEgress(sctx, tenantID, sessionID)
		found = n
		return err
	})
	if ledger != nil {
		lctx, lcancel := ledgerCtx(ctx)
		defer lcancel()
		switch {
		case err != nil:
			logLedger("mark_pending", ledger.MarkEgressStopPending(lctx, tenantID, sessionID, err.Error()), tenantID, sessionID)
		case found > 0:
			logLedger("mark_stopped", ledger.MarkEgressStopped(lctx, tenantID, sessionID), tenantID, sessionID)
		default:
			logLedger("settle", ledger.SettleEgressRecords(lctx, tenantID, sessionID, egressSettle), tenantID, sessionID)
		}
	}
	if err != nil {
		slog.Error("egress cleanup of an ended session failed; the reconciler will retry",
			"tenant_id", tenantID, "session_id", sessionID, "error", err)
		return fmt.Errorf("%w: session %s: %v", domain.ErrEgressStopFailed, sessionID, err)
	}
	return nil
}

// ReconcileTerminalEgress retries the egress stop of terminal sessions that still carry an open
// ledger row (stop_pending, a started egress whose inline cleanup never ran, or a start intent that
// never completed). ctx is the reconciler's OWN budget, separate from the sweepers': the batch is
// bounded in count and in total time, oldest due first, with exponential backoff per session.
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
		if err := u.cleanupEgress(ctx, item.TenantID, item.SessionID, false, true); err != nil {
			continue // logged and re-marked with backoff by cleanupEgress
		}
		stopped++
	}
	return stopped, nil
}
