package usecase

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 step 3: the supervisor's convergence worker. A crash between the terminal persist and the
// business update, a stream-service outage, or a lost callback leaves a stored record whose reconciled_at
// is still null; this scan finds it through the same retired-mapping pager the cleanup mirror uses and
// converges it. It runs independently of active failure detection (own goroutine, own cursor, a total
// deadline per batch), so it can neither starve nor be starved by it.
//
// ponytail: it re-reads every mapped P0 execution's record each cycle (cheap tenant-scoped reads, bounded
// by PageSize per interval). Add an unreconciled-only index/query when mapped history grows large.

// SetConverger enables P0-FB-019 step 3 convergence; call before Run. Nil keeps the 020 behavior.
func (s *FailureSupervisor) SetConverger(c *TerminalConverger) { s.deps.Converger = c }

var errConvergencePending = errors.New("business row has not converged yet")

// convergeRecorded converges the execution's record for the supervisor's own notify step. A diverged
// row is final (the step completes, reconciled_at stays null); anything pending is an error so the
// existing step backoff and counters apply.
func (s *FailureSupervisor) convergeRecorded(ctx context.Context, id executioncontract.Identity) error {
	result, err := s.deps.Converger.ConvergeIfRecorded(ctx, s.deps.Terminals, id)
	if err != nil {
		return err
	}
	if result == ConvergencePending || result == ConvergenceNoRecord {
		return errConvergencePending
	}
	return nil
}

func (s *FailureSupervisor) runConvergence(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		if err := s.scanConvergence(ctx); err != nil && ctx.Err() == nil {
			s.counters.cleanupErrors.Add(1)
			s.logger.Error("terminal convergence batch failed", "audit", "failure_supervisor", "error_class", supervisorErrClass(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *FailureSupervisor) scanConvergence(ctx context.Context) error {
	batchCtx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
	defer cancel()
	page, err := s.deps.CleanupSessions.ListCleanupRuntimeSessionsAfter(batchCtx, s.convergeCursor, s.cfg.PageSize)
	if err != nil {
		return err
	}
	if len(page) == 0 {
		s.convergeCursor = ""
		return nil
	}
	sem := make(chan struct{}, s.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, session := range page {
		if session == nil || session.ID <= s.convergeCursor {
			wg.Wait()
			return errors.New("convergence pager did not advance")
		}
		select {
		case sem <- struct{}{}:
		case <-batchCtx.Done():
			wg.Wait()
			return ctx.Err()
		}
		if batchCtx.Err() != nil {
			<-sem
			break
		}
		s.convergeCursor = session.ID
		wg.Add(1)
		go func(session *domain.AIRuntimeSession) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if recover() != nil {
					s.logger.Error("terminal convergence worker panicked", "audit", "failure_supervisor", "error_class", "panic")
				}
			}()
			s.convergeOne(batchCtx, session)
		}(session)
	}
	wg.Wait()
	return ctx.Err()
}

func (s *FailureSupervisor) convergeOne(ctx context.Context, session *domain.AIRuntimeSession) {
	id, err := executionIdentity(session)
	if err != nil {
		return
	}
	if prior, ok := s.convergeRetry.Load(id); ok && s.clock().Before(prior.(cleanupMirrorRetry).next) {
		return
	}
	retryLater := func(fault string) {
		attempts := 1
		if prior, ok := s.convergeRetry.Load(id); ok {
			attempts = prior.(cleanupMirrorRetry).attempts + 1
		}
		s.convergeRetry.Store(id, cleanupMirrorRetry{attempts, s.clock().Add(s.backoff(attempts)), fault})
		s.markStuck(session, "terminal_convergence", attempts)
	}
	result, err := s.deps.Converger.ConvergeIfRecorded(ctx, s.deps.Terminals, id)
	switch {
	case err != nil:
		retryLater("convergence_unknown")
	case result == ConvergencePending:
		retryLater("convergence_pending") // the business row is not terminal yet
	case result == ConvergenceDiverged:
		// Final and already logged loudly by the converger: look again only after a day (or a restart).
		s.convergeRetry.Store(id, cleanupMirrorRetry{1, s.clock().Add(24 * time.Hour), "convergence_diverged"})
	default: // reconciled, already reconciled, or no record
		s.convergeRetry.Delete(id)
	}
}
