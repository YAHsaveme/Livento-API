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

type cleanupMirrorRetry struct {
	attempts int
	next     time.Time
	fault    string
}

func (s *FailureSupervisor) scanCleanup(ctx context.Context) error {
	if s.deps.CleanupSessions == nil {
		return nil
	}
	after := ""
	for {
		readCtx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
		page, err := s.deps.CleanupSessions.ListCleanupRuntimeSessionsAfter(readCtx, after, s.cfg.PageSize)
		cancel()
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		next := page[len(page)-1].ID
		if next <= after {
			return errors.New("cleanup pager did not advance")
		}
		after = next
		sem := make(chan struct{}, s.cfg.Concurrency)
		var wg sync.WaitGroup
		for _, session := range page {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				wg.Wait()
				return ctx.Err()
			}
			wg.Add(1)
			go func(session *domain.AIRuntimeSession) {
				defer wg.Done()
				defer func() { <-sem }()
				attemptCtx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
				defer cancel()
				s.mirrorCleanup(attemptCtx, session)
			}(session)
		}
		wg.Wait()
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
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
			s.countFault(retry.fault)
			return
		}
	}
	retryLater := func(fault string) {
		attempts := 1
		if prior, ok := s.cleanupRetry.Load(key); ok {
			attempts = prior.(cleanupMirrorRetry).attempts + 1
		}
		s.cleanupRetry.Store(key, cleanupMirrorRetry{attempts, s.clock().Add(s.backoff(attempts)), fault})
		s.countFault(fault)
		s.markStuck(session, "cleanup_mirror", attempts)
	}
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
			s.countFault("cleanup_failed")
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
