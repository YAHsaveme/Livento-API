package usecase

import (
	"context"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// egressStopTimeout bounds every compensating or terminal-transition egress stop. It runs on its
// own deadline (not the caller's possibly cancelled context, and never unbounded), so a hung stop
// cannot hold a dedicated egress-lock connection (8 per replica) indefinitely.
var egressStopTimeout = 15 * time.Second // var so tests can shorten it

// localEgressLocks is the process-local stand-in for the PostgreSQL egress lock (dev and tests).
var localEgressLocks keyedMutex

// withEgressLock runs fn under the per-session egress lock: the PostgreSQL advisory lock when the
// repository has one, otherwise a process-local mutex. Egress start and terminal-transition
// egress stops share it.
func withEgressLock(ctx context.Context, repo any, tenantID, sessionID string, fn func() error) error {
	if locker, ok := repo.(domain.SessionEgressLocker); ok {
		return locker.WithEgressLock(ctx, tenantID, sessionID, fn)
	}
	defer localEgressLocks.lock(tenantID + ":" + sessionID)()
	return fn()
}

// stopEgressBounded stops one egress on its own deadline and reports a failure with the egress id.
func (u *liveKitRuntimeUsecase) stopEgressBounded(ctx context.Context, egressID string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressStopTimeout)
	defer cancel()
	if _, err := u.runtimeClient().StopEgress(sctx, egressID); err != nil {
		return fmt.Errorf("%w: egress %s: %v", domain.ErrEgressStopFailed, egressID, err)
	}
	return nil
}

// egressStopper is implemented by the LiveKit stream engine.
type egressStopper interface {
	StopActiveEgress(ctx context.Context, tenantID, sessionID string) error
}

// stopEgressAfterTransition runs after a session was committed as ending or terminal. Holding the
// egress lock it stops whatever egress is active: an egress start still in flight either finished
// before we got the lock (we see and stop its egress) or will re-read the session after us and see
// the new state (it stops its own egress). Either way no egress outlives the session.
func (u *streamUsecase) stopEgressAfterTransition(ctx context.Context, tenantID, sessionID string) error {
	stopper, ok := u.engine.(egressStopper)
	if !ok {
		return nil
	}
	return withEgressLock(ctx, u.repo, tenantID, sessionID, func() error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressStopTimeout)
		defer cancel()
		if err := stopper.StopActiveEgress(sctx, tenantID, sessionID); err != nil {
			return fmt.Errorf("%w: session %s: %v", domain.ErrEgressStopFailed, sessionID, err)
		}
		return nil
	})
}
