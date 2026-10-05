package usecase

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 step 3: convergence outside the supervisor.
//
// The supervisor notify step converges the records it writes itself (convergeRecorded). Every other
// stored record (a Runtime terminal whose callback converged nothing because stream-service was down, a
// crash between the terminal persist and the business update) is found by ConvergenceScanner. It runs
// whenever business convergence is enabled and depends on neither LIVENTO_FAILURE_SUPERVISOR_ENABLED nor
// the supervisor, so the Runtime outbox can ack a stored record knowing the business row will follow.
// It pages the retired-mapping list with its own cursor and a total deadline per batch.
//
// ponytail: it re-reads every mapped P0 execution record each cycle (cheap tenant-scoped reads, bounded
// by PageSize per interval). Add an unreconciled-only index/query when mapped history grows large.

var errConvergencePending = errors.New("business row has not converged yet")

// SetConverger enables P0-FB-019 step 3 convergence in the notify step; call before Run. Nil keeps the 020 behavior.
func (s *FailureSupervisor) SetConverger(c *TerminalConverger) { s.deps.Converger = c }

// convergeRecorded converges the execution record for the supervisor notify step. A diverged or stale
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

type ConvergenceScannerConfig struct {
	Interval, ReadTimeout, BackoffBase, BackoffCap time.Duration
	PageSize, Concurrency                          int
	Clock                                          func() time.Time
	Logger                                         *slog.Logger
}

type ConvergenceScanner struct {
	cfg       ConvergenceScannerConfig
	sessions  SupervisorCleanupSessions
	terminals TerminalConvergenceReader
	converger *TerminalConverger
	cursor    string
	retry     sync.Map // exact execution identity -> cleanupMirrorRetry
}

func NewConvergenceScanner(cfg ConvergenceScannerConfig, sessions SupervisorCleanupSessions, terminals TerminalConvergenceReader, converger *TerminalConverger) (*ConvergenceScanner, error) {
	if sessions == nil || terminals == nil || converger == nil {
		return nil, errors.New("convergence scanner needs the mapping pager, the terminal reader and the converger")
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.Interval, 10*time.Second)
	def(&cfg.ReadTimeout, DefaultExecutionProbeTimeout)
	def(&cfg.BackoffBase, 5*time.Second)
	def(&cfg.BackoffCap, 5*time.Minute)
	if cfg.PageSize <= 0 {
		cfg.PageSize = 200
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 8
	}
	if cfg.Clock == nil {
		cfg.Clock = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &ConvergenceScanner{cfg: cfg, sessions: sessions, terminals: terminals, converger: converger}, nil
}

func (s *ConvergenceScanner) Run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		if err := s.Scan(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.Error("terminal convergence batch failed", "audit", "terminal_convergence", "error_class", supervisorErrClass(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *ConvergenceScanner) backoff(attempts int) time.Duration {
	d := s.cfg.BackoffBase
	for i := 1; i < attempts && d < s.cfg.BackoffCap; i++ {
		d *= 2
	}
	return min(d, s.cfg.BackoffCap)
}

// Scan converges one page of mapped executions.
func (s *ConvergenceScanner) Scan(ctx context.Context) error {
	batchCtx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
	defer cancel()
	page, err := s.sessions.ListCleanupRuntimeSessionsAfter(batchCtx, s.cursor, s.cfg.PageSize)
	if err != nil {
		return err
	}
	if len(page) == 0 {
		s.cursor = ""
		return nil
	}
	sem := make(chan struct{}, s.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, session := range page {
		if session == nil || session.ID <= s.cursor {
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
		s.cursor = session.ID
		wg.Add(1)
		go func(session *domain.AIRuntimeSession) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if recover() != nil {
					s.cfg.Logger.Error("terminal convergence worker panicked", "audit", "terminal_convergence", "error_class", "panic")
				}
			}()
			s.convergeOne(batchCtx, session)
		}(session)
	}
	wg.Wait()
	return ctx.Err()
}

func (s *ConvergenceScanner) convergeOne(ctx context.Context, session *domain.AIRuntimeSession) {
	id, err := executionIdentity(session)
	if err != nil {
		return
	}
	now := s.cfg.Clock()
	if prior, ok := s.retry.Load(id); ok && now.Before(prior.(cleanupMirrorRetry).next) {
		return
	}
	later := func(fault string) {
		attempts := 1
		if prior, ok := s.retry.Load(id); ok {
			attempts = prior.(cleanupMirrorRetry).attempts + 1
		}
		s.retry.Store(id, cleanupMirrorRetry{attempts, now.Add(s.backoff(attempts)), fault})
		s.cfg.Logger.Warn("terminal convergence is pending", "audit", "terminal_convergence", "stream_session_id", id.BusinessSessionID, "fault", fault, "attempts", attempts)
	}
	result, err := s.converger.ConvergeIfRecorded(ctx, s.terminals, id)
	switch {
	case err != nil:
		later("convergence_unknown")
	case result == ConvergencePending:
		later("convergence_pending") // the business row is not terminal yet
	case result == ConvergenceDiverged:
		// Final and already logged loudly by the converger: look again only after a day (or a restart).
		s.retry.Store(id, cleanupMirrorRetry{1, now.Add(24 * time.Hour), "convergence_diverged"})
	default: // reconciled, already reconciled, stale or no record
		s.retry.Delete(id)
	}
}
