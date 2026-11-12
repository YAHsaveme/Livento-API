package usecase

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// Cleanup work survives runtime retirement. The pager reads mappings, never
// cross-tenant terminal rows; every subsequent access carries exact identity.
type SupervisorCleanupSessions interface {
	ListCleanupRuntimeSessionsAfter(context.Context, string, int) ([]*domain.AIRuntimeSession, error)
}
type SupervisorCleanupTerminals interface {
	MergeTerminalCleanup(context.Context, executioncontract.Identity, executioncontract.Cleanup) (bool, error)
}

// cleanupStuckAfterAttempts is the consecutive cleanup-mirror failures before the ERROR/stuck gauge (about 15s of backoff).
const cleanupStuckAfterAttempts = 3

type cleanupMirrorRetry struct {
	attempts int
	next     time.Time
	fault    string
}

// Historical cleanup never runs inline with active failure detection. Each
// independent batch has a total deadline and resumes after its last queued row.
func (s *FailureSupervisor) runCleanup(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		if err := s.scanCleanup(ctx); err != nil && ctx.Err() == nil {
			s.counters.cleanupErrors.Add(1)
			s.logger.Error("cleanup mirror batch failed", "audit", "failure_supervisor", "error_class", supervisorErrClass(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *FailureSupervisor) scanCleanup(ctx context.Context) error {
	if s.deps.CleanupSessions == nil {
		return nil
	}
	defer func() {
		var pending int64
		s.cleanupRetry.Range(func(_, _ any) bool { pending++; return true })
		s.counters.cleanupPending.Store(pending)
	}()
	batchCtx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
	defer cancel()
	page, err := s.deps.CleanupSessions.ListCleanupRuntimeSessionsAfter(batchCtx, s.cleanupCursor, s.cfg.PageSize)
	if err != nil {
		return err
	}
	if len(page) == 0 {
		s.cleanupCursor = ""
		return nil
	}
	sem := make(chan struct{}, s.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, session := range page {
		if session == nil || session.ID <= s.cleanupCursor {
			wg.Wait()
			return errors.New("cleanup pager did not advance")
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
		s.cleanupCursor = session.ID
		wg.Add(1)
		go func(session *domain.AIRuntimeSession) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if recover() != nil {
					s.counters.cleanupErrors.Add(1)
					s.logger.Error("cleanup mirror worker panicked", "audit", "failure_supervisor", "error_class", "panic")
				}
			}()
			s.mirrorCleanup(batchCtx, session)
		}(session)
	}
	wg.Wait()
	return ctx.Err()
}

func (s *FailureSupervisor) mirrorCleanup(ctx context.Context, session *domain.AIRuntimeSession) {
	id, err := executionIdentity(session)
	if err != nil {
		return
	}
	key := id
	if prior, ok := s.cleanupRetry.Load(key); ok {
		retry := prior.(cleanupMirrorRetry)
		if s.clock().Before(retry.next) {
			// Cached pending work remains in the independent pending gauge.
			return
		}
	}
	retryLater := func(fault string) {
		attempts := 1
		if prior, ok := s.cleanupRetry.Load(key); ok {
			attempts = prior.(cleanupMirrorRetry).attempts + 1
		}
		s.cleanupRetry.Store(key, cleanupMirrorRetry{attempts, s.clock().Add(s.backoff(attempts)), fault})
		if fault == "cleanup_unknown" {
			s.counters.cleanupErrors.Add(1)
		}
		// A first failure is usually a startup race (peer service or key not ready yet: on one restart every old
		// session reported "stuck" at attempts=1, then recovered on the next backoff). Only repeats are stuck.
		if attempts >= cleanupStuckAfterAttempts {
			s.markStuck(session, "cleanup_mirror", attempts)
		}
	}
	s.counters.cleanupChecked.Add(1)
	terminal, err := s.deps.Terminals.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	if errors.Is(err, domain.ErrTerminalNotFound) {
		s.cleanupRetry.Delete(key)
		return
	}
	if err != nil || terminal == nil || terminal.Identity.RuntimeSessionID != id.RuntimeSessionID {
		retryLater("cleanup_unknown")
		return
	}
	health, err := s.deps.Media.MediaHealth(ctx, id)
	if errors.Is(err, ErrMediaHealthAbsent) &&
		(terminal.Cleanup.Status == executioncontract.CleanupSucceeded || terminal.Cleanup.Status == executioncontract.CleanupFailed) {
		// The session never joined media, so there is no media teardown to mirror and its cleanup already ended: retrying
		// would only repeat the same 404 and keep a "stuck" error alive forever. Nothing is written or downgraded.
		s.cleanupRetry.Delete(key)
		return
	}
	if err != nil || health.Cleanup == nil {
		retryLater("cleanup_unknown")
		return
	}
	incoming, final, valid := terminalMediaCleanup(*health.Cleanup)
	if !valid {
		retryLater("cleanup_unknown")
		return
	}
	// A succeeded Runtime cleanup only describes its owned teardown. Missing
	// API refs stay unknown, and its status cannot be downgraded by this mirror.
	if _, err := s.deps.CleanupTerminals.MergeTerminalCleanup(ctx, id, incoming); err != nil {
		retryLater("cleanup_unknown")
		return
	}
	if !final {
		retryLater("cleanup_pending")
	} else {
		s.cleanupRetry.Delete(key)
		if incoming.Status == executioncontract.CleanupFailed {
			s.counters.cleanupFailed.Add(1)
		}
	}
}

func terminalMediaCleanup(observation MediaCleanupObservation) (executioncontract.Cleanup, bool, bool) {
	out := executioncontract.Cleanup{Status: executioncontract.CleanupPending, Attempts: observation.Attempts}
	if observation.Attempts < 0 || observation.Attempts > 1000000 {
		return out, false, false
	}
	switch observation.Status {
	case "pending":
		if observation.Attempts > 0 {
			out.Status = executioncontract.CleanupRetrying
		}
	case "done":
		out.Status = executioncontract.CleanupSucceeded
	case "failed":
		out.Status = executioncontract.CleanupFailed
	default:
		return out, false, false
	}
	if observation.LastErrorClass != "" {
		// These are stream-service's sanitized cleanup outcomes, never provider text.
		switch observation.LastErrorClass {
		case "cleanup_retry", "cleanup_failed":
			value := observation.LastErrorClass
			out.LastErrorClass = &value
		default:
			return out, false, false
		}
	}
	ref := func(key string, allowed ...string) *string {
		value := observation.Refs[key]
		for _, expected := range allowed {
			if value == expected {
				copy := value
				return &copy
			}
		}
		return nil
	}
	out.Refs.Egress = ref("egress", "stopped", "absent")
	out.Refs.PlatformLive = ref("platform_live", "ended", "not_published")
	final := observation.Status == "done" || observation.Status == "failed"
	if observation.Status == "done" && (out.Refs.Egress == nil || out.Refs.PlatformLive == nil) {
		return out, false, false
	}
	return out, final, true
}
