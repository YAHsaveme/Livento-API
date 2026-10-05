package usecase

// P0-FB-020: the API failure supervisor (default off, LIVENTO_FAILURE_SUPERVISOR_ENABLED).
//
// A crashed sender cannot report its own death, so the API watches every active P0 runtime
// session from server-held evidence and, when a failure is confirmed, drives the session to a
// safe terminal through the EXISTING frozen paths only: the C-TERMINAL-001 record
// (source=api_supervisor), the runtime-failed stream callback, the supervisor fence command and
// the runtime Stop. It never maps ENDED or CANCELED, never touches credits (it only writes
// liveness), and never restores a session (DR-DELIVERY-002).
//
// Every step is idempotent and its progress is durable, so a restart or a second replica
// resumes without a second effect. Nothing retries invisibly: a stuck step logs at ERROR and is
// counted.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// FailureSupervisorConfig holds DR-CONFIG-001 TEMPORARY_IMPLEMENTATION_DEFAULT values. None is a
// Business Rule.
type FailureSupervisorConfig struct {
	Interval    time.Duration // scan period
	PageSize    int
	Concurrency int // sessions examined in parallel within a scan
	ReadTimeout time.Duration

	RuntimeLostGrace     time.Duration // F1: unreachable from the durable first-seen time
	RuntimeTerminalGrace time.Duration // F2: the Runtime reported failed and no record arrived
	UnhealthyGrace       time.Duration // F3: healthy=false from the durable first-seen time
	LeaseBackstopGrace   time.Duration // F4: after the API lease end while the Runtime is still live
	MediaFaultGrace      time.Duration // F5: media unusable (including a zombie egress)
	PlatformFaultGrace   time.Duration // F6: platform ingest unhealthy
	LiveGoneGrace        time.Duration // F7: the Live was ended or deleted outside Livento
	LiveGoneRecheckGap   time.Duration // F7: two definitive readings at least this far apart
	StartingMax          time.Duration // F8: a runtime row still starting
	StoppingStaleAfter   time.Duration // F10: a runtime row left stopping by a crash inside Stop
	OrphanGrace          time.Duration // F9: an active runtime row for a terminal business session

	LivenessWriteInterval  time.Duration
	FenceMaxAttempts       int
	NotifyMaxAttempts      int
	BackoffBase            time.Duration
	BackoffCap             time.Duration
	StuckLogInterval       time.Duration
	SoftWriteInterval      time.Duration // soft state (last ok, last sequence) is persisted at most this often
	MediaObservationMaxAge time.Duration // a provider observation older than this is unknown
}

func (c FailureSupervisorConfig) withDefaults() FailureSupervisorConfig {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	defInt := func(d *int, v int) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&c.Interval, 10*time.Second)
	defInt(&c.PageSize, 200)
	defInt(&c.Concurrency, 8)
	def(&c.ReadTimeout, DefaultExecutionProbeTimeout)
	def(&c.RuntimeLostGrace, 90*time.Second)
	def(&c.RuntimeTerminalGrace, 120*time.Second)
	def(&c.UnhealthyGrace, 120*time.Second)
	def(&c.LeaseBackstopGrace, 60*time.Second)
	def(&c.MediaFaultGrace, 120*time.Second)
	def(&c.PlatformFaultGrace, 180*time.Second)
	def(&c.LiveGoneGrace, 30*time.Second)
	def(&c.LiveGoneRecheckGap, 15*time.Second)
	def(&c.StartingMax, 15*time.Minute)
	def(&c.StoppingStaleAfter, 5*time.Minute)
	def(&c.OrphanGrace, 120*time.Second)
	def(&c.LivenessWriteInterval, 30*time.Second)
	defInt(&c.FenceMaxAttempts, 12)
	defInt(&c.NotifyMaxAttempts, 12)
	def(&c.BackoffBase, 5*time.Second)
	def(&c.BackoffCap, 5*time.Minute)
	def(&c.StuckLogInterval, 5*time.Minute)
	def(&c.SoftWriteInterval, 5*time.Minute)
	def(&c.MediaObservationMaxAge, time.Minute)
	return c
}

// SupervisorSessions is the runtime-session repository surface the supervisor needs.
type SupervisorSessions interface {
	ListActiveRuntimeSessionsAfter(ctx context.Context, afterID string, limit int) ([]*domain.AIRuntimeSession, error)
	MergeRuntimeSessionMetadata(ctx context.Context, tenantID, streamSessionID string, patch map[string]any) (*domain.AIRuntimeSession, error)
	GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error)
	GetRuntimeSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error)
	MarkRuntimeSessionStatus(ctx context.Context, tenantID, streamSessionID, status, lastError string, occurredAt time.Time) (*domain.AIRuntimeSession, error)
	domain.RuntimeSessionSupervision
}

// SupervisorExecution reads the execution through the control usecase, which also records the
// API-held liveness evidence and notifies a Runtime-reported failed phase.
type SupervisorExecution interface {
	GetExecution(ctx context.Context, tenantID, streamSessionID string) (executioncontract.State, executioncontract.Capabilities, error)
}

// SupervisorFence is the control usecase's fence and stop.
type SupervisorFence interface {
	RequestSupervisorEnd(ctx context.Context, tenantID, streamSessionID, expectedGeneration string) (executioncontract.CommandOutcome, bool, error)
	Stop(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error)
}

// SupervisorTerminals is the durable terminal store.
type SupervisorTerminals interface {
	domain.TerminalOutcomeRepository
	domain.TerminalReconciler
}

// SupervisorLease is the 018 lease loop's view (nil when enforcement is off).
type SupervisorLease interface {
	LeaseExpiry(identity executioncontract.Identity) (time.Time, bool)
}

// SupervisorLiveness writes last_liveness_at (nil when not configured).
type SupervisorLiveness interface {
	RecordLiveness(ctx context.Context, identity executioncontract.Identity, at time.Time) error
}

// FailureSupervisorDeps are the ports. Notifier, Observer, Lease, Liveness and Media are optional.
type FailureSupervisorDeps struct {
	Sessions         SupervisorSessions
	Execution        SupervisorExecution
	Fence            SupervisorFence
	Terminals        SupervisorTerminals
	Notifier         StreamRuntimeFailedNotifier
	Observer         RuntimeSessionObserver
	Lease            SupervisorLease
	Liveness         SupervisorLiveness
	Media            SupervisorMedia
	CleanupSessions  SupervisorCleanupSessions
	CleanupTerminals SupervisorCleanupTerminals
	// Converger (P0-FB-019 step 3, optional) makes reconciled_at truthful: it is stamped only after the
	// business row is read back and matches. Nil keeps the 020 behavior.
	Converger *TerminalConverger
	Logger    *slog.Logger
	Clock     func() time.Time
}

// FailureSupervisor scans active P0 runtime sessions and fails safely.
type FailureSupervisor struct {
	cfg      FailureSupervisorConfig
	deps     FailureSupervisorDeps
	counters *supervisorCounters
	clock    func() time.Time
	logger   *slog.Logger

	stuckMu        sync.Mutex
	stuckLast      map[string]time.Time // session id -> last ERROR line
	stuckNow       map[string]bool      // this scan
	cleanupCursor  string               // owned only by the cleanup worker
	convergeCursor string               // owned only by the convergence worker
	convergeRetry  sync.Map             // exact execution identity -> cleanupMirrorRetry
	cacheMu        sync.Mutex
	cleanupRetry   sync.Map             // exact execution identity -> cleanupMirrorRetry
	liveAt         map[string]time.Time // last successful liveness write per session (in memory: not persisted)
	obsCache       map[string]obsSnapshot
	startMu        sync.Mutex
	startRetry     map[string]*startRetryState // stale starting rows whose callback is still failing
	faultsNow      map[string]int64            // this scan
}

// NewFailureSupervisor validates the required ports. Missing ones fail closed at startup.
func NewFailureSupervisor(cfg FailureSupervisorConfig, deps FailureSupervisorDeps) (*FailureSupervisor, error) {
	if deps.Sessions == nil || deps.Execution == nil || deps.Fence == nil || deps.Terminals == nil {
		return nil, errors.New("failure supervisor needs the runtime sessions, execution reader, fence and terminal store")
	}
	if (deps.CleanupSessions == nil) != (deps.CleanupTerminals == nil) || (deps.CleanupSessions != nil && deps.Media == nil) {
		return nil, errors.New("failure supervisor cleanup requires mapping pager, terminal merger and media reader")
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.Clock == nil {
		deps.Clock = func() time.Time { return time.Now().UTC() }
	}
	if deps.Observer == nil {
		deps.Observer = NoopRuntimeSessionObserver{}
	}
	return &FailureSupervisor{cfg: cfg.withDefaults(), deps: deps, counters: newSupervisorCounters(), clock: deps.Clock,
		logger: deps.Logger, stuckLast: map[string]time.Time{}, startRetry: map[string]*startRetryState{},
		liveAt: map[string]time.Time{}, obsCache: map[string]obsSnapshot{}}, nil
}

// Health returns the counter snapshot.
func (s *FailureSupervisor) Health() SupervisorHealth { return s.counters.snapshot() }

// Run scans until ctx ends.
func (s *FailureSupervisor) Run(ctx context.Context) {
	if s.deps.Converger != nil && s.deps.CleanupSessions != nil {
		convergeCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); s.runConvergence(convergeCtx) }()
		defer func() { cancel(); <-done }()
	}
	if s.deps.CleanupSessions != nil {
		cleanupCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); s.runCleanup(cleanupCtx) }()
		defer func() { cancel(); <-done }()
	}
	s.logger.Info("failure supervisor started", "interval", s.cfg.Interval.String())
	ticker := time.NewTicker(s.cfg.Interval)
	defer ticker.Stop()
	for {
		if err := s.Scan(ctx); err != nil && ctx.Err() == nil {
			s.counters.scanErrors.Add(1)
			s.logger.Error("failure supervisor scan failed", "audit", "failure_supervisor", "outcome", "scan_error", "error_class", supervisorErrClass(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Scan examines every active session once, then the stale starting rows. It returns the first
// listing error; a single session's failure never stops the scan.
func (s *FailureSupervisor) Scan(ctx context.Context) error {
	s.stuckMu.Lock()
	s.stuckNow, s.faultsNow = map[string]bool{}, map[string]int64{}
	s.stuckMu.Unlock()
	var firstErr error
	after := ""
	for {
		page, err := s.deps.Sessions.ListActiveRuntimeSessionsAfter(ctx, after, s.cfg.PageSize)
		if err != nil {
			firstErr = err
			break
		}
		if len(page) == 0 {
			break
		}
		after = page[len(page)-1].ID
		s.runPage(ctx, page)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err := s.scanStarting(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.scanStopping(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	s.stuckMu.Lock()
	faults, stuck := s.faultsNow, int64(len(s.stuckNow))
	s.stuckMu.Unlock()
	s.counters.scans.Add(1)
	s.counters.setScan(faults, stuck, s.clock())
	return firstErr
}

func (s *FailureSupervisor) runPage(ctx context.Context, page []*domain.AIRuntimeSession) {
	sem := make(chan struct{}, s.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, session := range page {
		session := session
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					s.logger.Error("failure supervisor session check panicked", "audit", "failure_supervisor", "outcome", "panic", "stream_session_id", session.StreamSessionID)
				}
			}()
			s.counters.checked.Add(1)
			s.checkSession(ctx, session)
		}()
	}
	wg.Wait()
}

func supervisorErrClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, domain.ErrAIRuntimeUnavailable):
		return "runtime_unavailable"
	}
	return "error"
}

// backoff is BackoffBase doubling per attempt up to BackoffCap, with up to 10% jitter.
func (s *FailureSupervisor) backoff(attempts int) time.Duration {
	d := s.cfg.BackoffBase
	for i := 1; i < attempts && d < s.cfg.BackoffCap; i++ {
		d *= 2
	}
	d = min(d, s.cfg.BackoffCap)
	return d + time.Duration(rand.Float64()*0.1*float64(d))
}

func (s *FailureSupervisor) markStuck(session *domain.AIRuntimeSession, step string, attempts int) {
	s.stuckMu.Lock()
	defer s.stuckMu.Unlock()
	if s.stuckNow != nil {
		s.stuckNow[session.ID] = true
	}
	now := s.clock()
	if last, ok := s.stuckLast[session.ID]; ok && now.Sub(last) < s.cfg.StuckLogInterval {
		return
	}
	s.stuckLast[session.ID] = now
	s.logger.Error("failure supervisor step is stuck", "audit", "failure_supervisor", "outcome", "stuck",
		"stream_session_id", session.StreamSessionID, "step", step, "attempts", attempts)
}

func (s *FailureSupervisor) countFault(key string) {
	s.stuckMu.Lock()
	if s.faultsNow != nil {
		s.faultsNow[key]++
	}
	s.stuckMu.Unlock()
}

// persist merges the state when it differs from what was loaded.
func (s *FailureSupervisor) persist(ctx context.Context, session *domain.AIRuntimeSession, before, after supervisorState, extra map[string]any) error {
	if extra == nil && before.equal(after) {
		return nil
	}
	if extra == nil {
		// A healthy session's soft fields (last ok, last sequence) change every scan: write them at most
		// every SoftWriteInterval, and only together with a real change otherwise.
		soft := after
		soft.LastOKAt, soft.LastSequence, soft.SoftAt = before.LastOKAt, before.LastSequence, before.SoftAt
		if before.equal(soft) {
			now := s.clock()
			if before.SoftAt != nil && now.Sub(*before.SoftAt) < s.cfg.SoftWriteInterval {
				return nil
			}
			after.SoftAt = &now
		}
	}
	patch := after.patch()
	for k, v := range extra {
		patch[k] = v
	}
	_, err := s.deps.Sessions.MergeRuntimeSessionMetadata(context.WithoutCancel(ctx), session.TenantID, session.StreamSessionID, patch)
	return err
}

// ---- detection ----

type detector struct {
	key   string
	class executioncontract.FailureClass
	grace func(FailureSupervisorConfig) time.Duration
}

var (
	detRuntimeLost = detector{"runtime_lost", executioncontract.FailureRuntimeLost, func(c FailureSupervisorConfig) time.Duration { return c.RuntimeLostGrace }}
	detFailedPhase = detector{"runtime_failed_phase", executioncontract.FailureRuntimeError, func(c FailureSupervisorConfig) time.Duration { return c.RuntimeTerminalGrace }}
	detUnhealthy   = detector{"runtime_unhealthy", executioncontract.FailureRuntimeError, func(c FailureSupervisorConfig) time.Duration { return c.UnhealthyGrace }}
	detLease       = detector{"control_lost", executioncontract.FailureControlLost, func(c FailureSupervisorConfig) time.Duration { return c.LeaseBackstopGrace }}
	detMedia       = detector{"media_unusable", executioncontract.FailureMediaFailed, func(c FailureSupervisorConfig) time.Duration { return c.MediaFaultGrace }}
	detPlatform    = detector{"platform_unusable", executioncontract.FailurePlatformFailed, func(c FailureSupervisorConfig) time.Duration { return c.PlatformFaultGrace }}
	detLiveGone    = detector{"live_gone", executioncontract.FailurePlatformFailed, func(c FailureSupervisorConfig) time.Duration { return c.LiveGoneGrace }}
	allDetectors   = []detector{detRuntimeLost, detFailedPhase, detUnhealthy, detLease, detMedia, detPlatform, detLiveGone}
)

// span is how far apart a detector's first and latest conclusive observation must be: its grace,
// and for the Live-gone detector at least the recheck gap.
func (d detector) span(c FailureSupervisorConfig) time.Duration {
	if d.key == "live_gone" {
		return max(d.grace(c), c.LiveGoneRecheckGap)
	}
	return d.grace(c)
}

// observe records a CONCLUSIVE observation of a detector in this scan: active=false clears it;
// active=true records it. A fault whose previous conclusive observation is older than twice its
// grace starts over (an unknown stretch must not make an old fault look older). Unknown
// observations never call observe.
func (st *supervisorState) observe(d detector, active bool, now time.Time) {
	if !active {
		delete(st.Faults, d.key)
		return
	}
	now = now.UTC().Truncate(time.Microsecond)
	f, ok := st.Faults[d.key]
	if !ok || now.Sub(f.Last) > 2*d.span(st.cfg) {
		f = faultObs{First: now}
	}
	f.Last = now
	f.N++
	st.Faults[d.key] = f
	if st.fresh == nil {
		st.fresh = map[string]bool{}
	}
	st.fresh[d.key] = true
}

// confirmed returns the class to decide, if any open detector's grace has elapsed.
func (s *FailureSupervisor) confirmed(st supervisorState, now time.Time) (executioncontract.FailureClass, bool) {
	class, _, ok := s.confirmedSince(st, now)
	return class, ok
}

// confirmedSince also returns the first conclusive observation time of the deciding detector.
func (s *FailureSupervisor) confirmedSince(st supervisorState, now time.Time) (executioncontract.FailureClass, time.Time, bool) {
	var best executioncontract.FailureClass
	var first time.Time
	rank := len(supervisorClassOrder)
	for _, d := range allDetectors {
		f, ok := st.Faults[d.key]
		if !ok {
			continue
		}
		s.countFault(d.key)
		// Confirmation needs a CURRENT conclusive observation of this very detector and at least two
		// conclusive observations spanning the grace window (for the Live-gone detector also the
		// recheck gap): an error or a 503 keeps the detector pending but is never the evidence.
		span := d.span(s.cfg)
		if !st.fresh[d.key] || f.N < 2 || f.Last.Sub(f.First) < span {
			continue
		}
		for i, c := range supervisorClassOrder {
			if c == d.class && i < rank {
				best, rank, first = c, i, f.First
			}
		}
	}
	return best, first, rank < len(supervisorClassOrder)
}

func liveExecutionPhase(p executioncontract.Phase) bool {
	return p == executioncontract.Warming || p == executioncontract.Selling || p == executioncontract.Closing
}

// checkSession is one pass over one active runtime row.
func (s *FailureSupervisor) checkSession(ctx context.Context, session *domain.AIRuntimeSession) {
	identity, err := executionIdentity(session)
	if err != nil {
		return // not a P0 execution
	}
	before := loadSupervisorState(session.Metadata, identity.Generation)
	st := before.clone()
	st.cfg, st.fresh = s.cfg, map[string]bool{}
	now := s.clock().UTC().Truncate(time.Microsecond)
	if st.Decision != nil {
		s.complete(ctx, session, identity, before, st, now)
		return
	}
	orphanHandled, orphanForce := s.checkOrphan(ctx, session, identity, &st, now)
	if orphanHandled {
		_ = s.persist(ctx, session, before, st, nil)
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, s.cfg.ReadTimeout)
	state, _, readErr := s.deps.Execution.GetExecution(readCtx, session.TenantID, session.StreamSessionID)
	ownTimeout := errors.Is(readCtx.Err(), context.DeadlineExceeded)
	cancel()
	switch {
	case ctx.Err() != nil:
		return // the supervisor is shutting down: nothing learned
	case readErr != nil && errors.Is(readErr, domain.ErrAIRuntimeInvalidTransition):
		return // the Runtime serves another generation: not this execution's fault
	case readErr != nil:
		// Only a definite "no one answered" counts; any other answer (a 503 from a healthy but
		// not-ready Runtime) proves nothing either way.
		if executionUnreachable(readErr) || ownTimeout {
			st.observe(detRuntimeLost, true, now)
		}
	default:
		st.observe(detRuntimeLost, false, now)
		s.observeAnswer(ctx, session, identity, &st, state, now)
	}
	class, firstSeen, ok := s.confirmedSince(st, now)
	if !ok && orphanForce {
		firstSeen = now
		if st.OrphanSince != nil {
			firstSeen = *st.OrphanSince
		}
		// The business session already failed but the durable terminal record never arrived within
		// the bounded wait: write the supervisor's own record before the Runtime is stopped.
		class, ok = executioncontract.FailureRuntimeError, true
	}
	if ok {
		s.cacheMu.Lock()
		if c, ok := s.obsCache[session.StreamSessionID]; ok { // the soft fields are persisted lazily: use the newest read
			seq := c.seq
			st.LastPhase, st.LastSequence, st.FirstBroadcast, st.FirstPlayable = c.phase, &seq, c.first, c.playable
		}
		s.cacheMu.Unlock()
		st.Decision = &supervisorDecision{Class: string(class), DecidedAt: now, FirstSeen: firstSeen}
		s.counters.decided(string(class))
		s.logger.Warn("failure supervisor decided", "audit", "failure_supervisor", "outcome", "decided",
			"stream_session_id", identity.BusinessSessionID, "generation", identity.Generation, "class", string(class))
		if err := s.persist(ctx, session, before, st, nil); err != nil {
			s.logger.Error("failure supervisor could not persist its decision", "audit", "failure_supervisor", "outcome", "persist_failed",
				"stream_session_id", identity.BusinessSessionID, "error_class", supervisorErrClass(err))
			return // nothing was acted on: the next scan decides again from the same first-seen times
		}
		s.complete(ctx, session, identity, st.clone(), st, now)
		return
	}
	if err := s.persist(ctx, session, before, st, nil); err != nil {
		s.logger.Warn("failure supervisor state not persisted", "stream_session_id", identity.BusinessSessionID, "error_class", supervisorErrClass(err))
	}
}

// observeAnswer applies the detectors that need a successful Runtime read.
func (s *FailureSupervisor) observeAnswer(ctx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, st *supervisorState, state executioncontract.State, now time.Time) {
	st.LastPhase = string(state.Phase)
	seq := state.Sequence
	st.LastSequence = &seq
	st.FirstBroadcast = state.FirstBroadcast
	if state.FirstPlayableEvidenceID != "" {
		id := state.FirstPlayableEvidenceID
		st.FirstPlayable = &id
	}
	s.cacheMu.Lock()
	s.obsCache[session.StreamSessionID] = obsSnapshot{phase: st.LastPhase, seq: seq, first: st.FirstBroadcast, playable: st.FirstPlayable}
	s.cacheMu.Unlock()
	healthy := state.Healthy == nil || *state.Healthy
	switch state.Phase {
	case executioncontract.Failed:
		_, terminalErr := s.deps.Terminals.GetTerminal(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation)
		if terminalErr == nil {
			// The Runtime's own record (or an earlier one) exists: nothing to add.
			st.observe(detFailedPhase, false, now)
		} else if errors.Is(terminalErr, domain.ErrTerminalNotFound) {
			st.observe(detFailedPhase, true, now)
		}
		st.observe(detUnhealthy, false, now)
		st.observe(detLease, false, now)
		return
	case executioncontract.Ended, executioncontract.Ending:
		for _, d := range []detector{detFailedPhase, detUnhealthy, detLease, detMedia, detPlatform, detLiveGone} {
			st.observe(d, false, now)
		}
		return
	}
	st.observe(detFailedPhase, false, now)
	st.observe(detUnhealthy, !healthy, now)
	if liveExecutionPhase(state.Phase) && healthy {
		s.writeLiveness(ctx, identity, st, now)
	}
	if s.deps.Lease != nil {
		expiry, ok := s.deps.Lease.LeaseExpiry(identity)
		// Closing is excluded: the final lease covers it and the Runtime ends itself within it.
		st.observe(detLease, ok && (state.Phase == executioncontract.Warming || state.Phase == executioncontract.Selling) && now.After(expiry), now)
	}
	s.observeMedia(ctx, identity, st, state, now)
	t := now
	st.LastOKAt = &t
}

// writeLiveness records a positive liveness observation, throttled; a failure never blocks supervision.
func (s *FailureSupervisor) writeLiveness(ctx context.Context, identity executioncontract.Identity, st *supervisorState, now time.Time) {
	if s.deps.Liveness == nil {
		return
	}
	s.cacheMu.Lock()
	last, seen := s.liveAt[identity.BusinessSessionID]
	s.cacheMu.Unlock()
	if seen && now.Sub(last) < s.cfg.LivenessWriteInterval {
		return
	}
	if err := s.deps.Liveness.RecordLiveness(ctx, identity, now); err != nil {
		s.counters.livenessErrors.Add(1)
		s.logger.Warn("failure supervisor liveness write failed", "stream_session_id", identity.BusinessSessionID, "error_class", supervisorErrClass(err))
		return
	}
	s.counters.livenessWrites.Add(1)
	s.cacheMu.Lock()
	s.liveAt[identity.BusinessSessionID] = now
	s.cacheMu.Unlock()
}

// isTerminalStreamStatus reports a business status with a recorded outcome.
func isTerminalStreamStatus(status string) bool {
	switch status {
	case "failed", "ended", "canceled":
		return true
	}
	return false
}

// checkOrphan (F9): an active runtime row for a terminal business session means a lifecycle
// event was lost. After OrphanGrace the Runtime is stopped. No terminal record: the business
// outcome already exists. It returns true when it handled the session this pass.
func (s *FailureSupervisor) checkOrphan(ctx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, st *supervisorState, now time.Time) (handled, forceDecision bool) {
	binding, err := s.deps.Sessions.GetStreamBinding(ctx, session.TenantID, session.StreamSessionID)
	status := ""
	if err == nil && binding != nil {
		status = strings.ToLower(strings.TrimSpace(binding.StreamStatus))
	}
	if !isTerminalStreamStatus(status) {
		st.OrphanSince = nil
		return false, false
	}
	if st.OrphanSince == nil {
		t := now
		st.OrphanSince = &t
		return true, false
	}
	if status == "failed" {
		// A FAILED business session must have its durable terminal record before the Runtime is
		// stopped (the real execution read already fails the stream the moment the Runtime reports
		// failed, so F2's own wait would otherwise be bypassed forever). Until it exists, detection
		// keeps running; after the bounded wait the supervisor writes its own record.
		_, terr := s.deps.Terminals.GetTerminal(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation)
		switch {
		case terr == nil:
		case errors.Is(terr, domain.ErrTerminalNotFound):
			return false, now.Sub(*st.OrphanSince) >= s.cfg.OrphanGrace
		default:
			return true, false // unknown: wait
		}
	}
	if now.Sub(*st.OrphanSince) < s.cfg.OrphanGrace {
		return true, false
	}
	if s.deps.Observer != nil {
		s.deps.Observer.Stop(session.StreamSessionID)
	}
	// The same bounded attempts, backoff, stuck ERROR and mark-lost as a decided session's stop. The
	// attempt is persisted BEFORE the stop so a crash inside it still advances the bound.
	if st.Orphan == nil {
		st.Orphan = &orphanStop{}
	}
	if now.Before(st.Orphan.NextAt) {
		return true, false
	}
	if st.Orphan.Attempts >= s.cfg.FenceMaxAttempts {
		// exhausted (a Stop that keeps crashing never returns a failure): abandon without repeating it
		s.markStuck(session, "orphan_stop", st.Orphan.Attempts)
		changed, lerr := s.deps.Sessions.MarkRuntimeSessionLost(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation, "orphan_runtime", now)
		if lerr == nil {
			s.counters.fenceAbandoned.Add(1)
			s.logger.Error("failure supervisor abandoned an orphan runtime", "audit", "failure_supervisor", "outcome", "fence_abandoned",
				"stream_session_id", session.StreamSessionID, "row_marked_lost", changed, "error_class", "attempts_exhausted")
		}
		return true, false
	}
	prev := st.clone()
	st.Orphan.Attempts++
	if err := s.persist(ctx, session, prev, *st, nil); err != nil {
		return true, false
	}
	done, wait, stopErr := s.stopRuntime(ctx, identity)
	switch {
	case done:
		s.counters.orphansStopped.Add(1)
		st.Orphan = nil
		s.logger.Warn("failure supervisor stopped an orphan runtime", "audit", "failure_supervisor", "outcome", "orphan_stopped", "stream_session_id", session.StreamSessionID)
	case wait:
		st.Orphan.NextAt = now.Add(s.backoff(st.Orphan.Attempts))
	default:
		st.Orphan.NextAt = now.Add(s.backoff(st.Orphan.Attempts))
		s.logger.Warn("failure supervisor could not stop an orphan runtime", "stream_session_id", session.StreamSessionID,
			"attempts", st.Orphan.Attempts, "error_class", supervisorErrClass(stopErr))
		if st.Orphan.Attempts >= s.cfg.FenceMaxAttempts {
			s.markStuck(session, "orphan_stop", st.Orphan.Attempts)
			changed, lerr := s.deps.Sessions.MarkRuntimeSessionLost(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation, "orphan_runtime", now)
			if lerr == nil {
				s.counters.fenceAbandoned.Add(1)
				s.logger.Error("failure supervisor abandoned an orphan runtime", "audit", "failure_supervisor", "outcome", "fence_abandoned",
					"stream_session_id", session.StreamSessionID, "row_marked_lost", changed, "error_class", supervisorErrClass(stopErr))
			}
		}
	}
	return true, false
}

// ---- stale starting rows (F8) ----

type startRetryState struct {
	attempts int
	next     time.Time
}

// scanStarting fails a runtime row that never finished starting (a crash during start) and the
// preparing stream behind it. The stream-service callback comes FIRST: the row stays `starting`
// (and is listed again) until the callback was accepted or finally rejected, so a crash or a
// failing callback never strands the stream; retries back off and are loud when stuck.
func (s *FailureSupervisor) scanStarting(ctx context.Context) error {
	now := s.clock()
	after := ""
	for {
		page, err := s.deps.Sessions.ListStaleStartingRuntimeSessionsAfter(ctx, now.Add(-s.cfg.StartingMax), after, s.cfg.PageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, session := range page {
			after = session.ID
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.failStaleStarting(ctx, session, now)
		}
	}
}

func (s *FailureSupervisor) failStaleStarting(ctx context.Context, session *domain.AIRuntimeSession, now time.Time) {
	if session == nil || session.Metadata["execution_contract"] != executioncontract.Version {
		return // legacy rows are outside P0 supervision
	}
	s.startMu.Lock()
	retry := s.startRetry[session.ID]
	s.startMu.Unlock()
	if retry != nil && now.Before(retry.next) {
		return
	}
	if s.deps.Notifier != nil {
		err := s.deps.Notifier.MarkRuntimeFailed(context.WithoutCancel(ctx), StreamRuntimeFailedNotification{
			TenantID: session.TenantID, StreamSessionID: session.StreamSessionID,
			Reason: "runtime_start_timeout", Generation: executionGeneration(session),
		})
		if err != nil && !errors.Is(err, ErrStreamCallbackRejected) {
			s.counters.notifyFailed.Add(1)
			s.startMu.Lock()
			if retry == nil {
				retry = &startRetryState{}
				s.startRetry[session.ID] = retry
			}
			retry.attempts++
			retry.next = now.Add(s.backoff(retry.attempts))
			attempts := retry.attempts
			s.startMu.Unlock()
			if attempts >= s.cfg.NotifyMaxAttempts {
				s.markStuck(session, "starting_notify", attempts)
			} else {
				s.logger.Warn("failure supervisor could not notify a failed start; the row stays starting", "audit", "failure_supervisor",
					"outcome", "notify_failed", "stream_session_id", session.StreamSessionID, "attempts", attempts, "error_class", supervisorErrClass(err))
			}
			return
		}
	}
	// the stream knows: now retire the row (a concurrent start completion or another replica may have won)
	if _, err := s.deps.Sessions.MarkRuntimeSessionStatus(ctx, session.TenantID, session.StreamSessionID,
		domain.AIRuntimeSessionStatusFailed, "runtime_start_timeout", now); err != nil {
		return
	}
	s.startMu.Lock()
	delete(s.startRetry, session.ID)
	s.startMu.Unlock()
	s.counters.startingFailed.Add(1)
	s.logger.Warn("failure supervisor failed a stale starting runtime", "audit", "failure_supervisor", "outcome", "starting_failed",
		"stream_session_id", session.StreamSessionID)
}

// scanStopping resumes a runtime row a crash left in `stopping` (Stop persists it before contacting
// the Runtime, and neither the active nor the starting scan sees it). The compare-and-swap puts it
// back to active, where the lifecycle consumer or this supervisor's decision steps stop it again
// (bounded attempts, then marked lost with an ERROR).
func (s *FailureSupervisor) scanStopping(ctx context.Context) error {
	now := s.clock()
	after := ""
	for {
		page, err := s.deps.Sessions.ListStaleStoppingRuntimeSessionsAfter(ctx, now.Add(-s.cfg.StoppingStaleAfter), after, s.cfg.PageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, session := range page {
			after = session.ID
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if session.Metadata["execution_contract"] != executioncontract.Version {
				continue // legacy rows are outside P0 supervision
			}
			if _, err := s.deps.Sessions.MarkRuntimeSessionStatus(ctx, session.TenantID, session.StreamSessionID,
				domain.AIRuntimeSessionStatusActive, "stop_interrupted", now); err != nil {
				continue // another replica or the stop itself finished
			}
			s.counters.stoppingResumed.Add(1)
			s.logger.Warn("failure supervisor resumed an interrupted stop", "audit", "failure_supervisor", "outcome", "stopping_resumed",
				"stream_session_id", session.StreamSessionID)
		}
	}
}

// ---- the decision and its fixed step order (D4) ----

var errAdoptedNonFailed = errors.New("an existing terminal outcome is not FAILED")

// complete runs the remaining steps, in order, stopping at the first one that is not due or fails.
func (s *FailureSupervisor) complete(ctx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, loaded, st supervisorState, now time.Time) {
	d := st.Decision
	if d == nil || d.Finished {
		return
	}
	class := executioncontract.FailureClass(d.Class)
	for _, step := range supervisorSteps {
		if d.stepDone(step) {
			continue
		}
		if at, ok := d.NextAt[step]; ok && now.Before(at) {
			return
		}
		err := s.runStep(ctx, session, identity, &st, class, step, now)
		switch {
		case err == nil:
			d.markDone(step)
		case errors.Is(err, errAdoptedNonFailed):
			d.Finished, d.Note = true, "adopted_non_failed"
		case errors.Is(err, errStale):
			d.Finished, d.Note = true, "stale"
		case errors.Is(err, errStepWait):
			// another replica is mid-stop: not done, not a failure; look again after a backoff
			if d.NextAt == nil {
				d.Attempts, d.NextAt = map[string]int{}, map[string]time.Time{}
			}
			d.NextAt[step] = now.Add(s.backoff(max(d.Attempts[step], 1)))
		default:
			if d.Attempts == nil {
				d.Attempts, d.NextAt = map[string]int{}, map[string]time.Time{}
			}
			if step != stepFence { // the fence counts its attempt BEFORE it acts (see fence)
				d.Attempts[step]++
			}
			d.NextAt[step] = now.Add(s.backoff(d.Attempts[step]))
			s.logger.Warn("failure supervisor step failed", "audit", "failure_supervisor", "outcome", "step_failed",
				"stream_session_id", identity.BusinessSessionID, "step", step, "attempts", d.Attempts[step], "error_class", supervisorErrClass(err))
			if step == stepNotify {
				s.counters.notifyFailed.Add(1)
			}
			if step == stepFence {
				s.counters.fenceFailed.Add(1)
			}
			capN := s.cfg.NotifyMaxAttempts
			if step == stepFence {
				capN = s.cfg.FenceMaxAttempts
			}
			if d.Attempts[step] >= capN {
				s.markStuck(session, step, d.Attempts[step])
			}
		}
		if err := s.persist(ctx, session, loaded, st, nil); err != nil {
			s.logger.Error("failure supervisor could not persist progress", "audit", "failure_supervisor", "outcome", "persist_failed",
				"stream_session_id", identity.BusinessSessionID, "step", step, "error_class", supervisorErrClass(err))
			return
		}
		loaded = st.clone()
		if err != nil && !errors.Is(err, errAdoptedNonFailed) && !errors.Is(err, errStale) {
			return // a failed step (or a wait) is retried on a later scan, never skipped
		}
		if d.Finished {
			return
		}
	}
	if d.allDone() && !d.Finished {
		d.Finished, d.Note = true, "retired"
		_ = s.persist(ctx, session, loaded, st, nil)
		s.logger.Warn("failure supervisor completed", "audit", "failure_supervisor", "outcome", "completed",
			"stream_session_id", identity.BusinessSessionID, "generation", identity.Generation, "class", d.Class)
	}
}

func firstSeenOf(d *supervisorDecision) time.Time {
	if d.FirstSeen.IsZero() {
		return d.DecidedAt
	}
	return d.FirstSeen
}

var errStale = errors.New("the execution mapping moved on")
var errStepWait = errors.New("another replica is mid-stop")

type obsSnapshot struct {
	phase    string
	seq      uint64
	first    bool
	playable *string
}

// stopRuntime makes ONE stop attempt. done only when the row is confirmed gone from active
// (our Stop succeeded, or the row is stopped/failed/missing). InvalidTransition on a `stopping`
// row means someone else is mid-stop: wait, never done.
func (s *FailureSupervisor) stopRuntime(ctx context.Context, identity executioncontract.Identity) (done, wait bool, err error) {
	_, err = s.deps.Fence.Stop(ctx, identity.TenantID, identity.BusinessSessionID)
	switch {
	case err == nil, errors.Is(err, domain.ErrAIRuntimeSessionNotFound):
		return true, false, nil
	case errors.Is(err, domain.ErrAIRuntimeInvalidTransition):
		row, gerr := s.deps.Sessions.GetRuntimeSession(ctx, identity.TenantID, identity.BusinessSessionID)
		switch {
		case errors.Is(gerr, domain.ErrAIRuntimeSessionNotFound):
			return true, false, nil
		case gerr != nil:
			return false, false, gerr
		}
		switch row.Status {
		case domain.AIRuntimeSessionStatusStopped, domain.AIRuntimeSessionStatusFailed:
			return true, false, nil
		case domain.AIRuntimeSessionStatusStopping:
			return false, true, nil
		}
		return false, false, err // still active/starting: a lost race, retry
	}
	return false, false, err
}

func (s *FailureSupervisor) runStep(ctx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, st *supervisorState, class executioncontract.FailureClass, step string, now time.Time) error {
	d := st.Decision
	switch step {
	case stepRecord:
		record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{
			Identity: identity, Class: class, DetectedAt: firstSeenOf(d), RecordedAt: d.DecidedAt, LastSequence: st.LastSequence,
			FirstAIBroadcast: st.FirstBroadcast, FirstPlayableEvidenceID: st.FirstPlayable,
		})
		_, err := s.deps.Terminals.RecordTerminal(ctx, record)
		var rejection *domain.TerminalRejection
		switch {
		case err == nil:
			s.counters.terminals.Add(1)
			return nil
		case errors.As(err, &rejection):
			s.counters.adopted.Add(1)
			if rejection.Existing.BusinessOutcome != executioncontract.OutcomeFailed {
				s.logger.Warn("failure supervisor adopted an existing non-failed outcome", "audit", "failure_supervisor", "outcome", "adopted",
					"stream_session_id", identity.BusinessSessionID, "existing_outcome", string(rejection.Existing.BusinessOutcome))
				return errAdoptedNonFailed
			}
			return nil // FAILED already recorded (the Runtime's own record): the rest still applies
		case errors.Is(err, domain.ErrTerminalStaleGeneration), errors.Is(err, domain.ErrTerminalUnknownSession), errors.Is(err, domain.ErrTerminalBindingMismatch):
			return errStale
		}
		return err
	case stepEvidence:
		_, err := s.deps.Sessions.MergeRuntimeSessionMetadata(context.WithoutCancel(ctx), session.TenantID, session.StreamSessionID, map[string]any{
			executioncontract.MetaTerminalPhase: string(executioncontract.Failed), executioncontract.MetaTerminalGeneration: identity.Generation,
		})
		return err
	case stepLease:
		s.deps.Observer.Stop(session.StreamSessionID)
		return nil
	case stepNotify:
		if s.deps.Notifier != nil {
			err := s.deps.Notifier.MarkRuntimeFailed(context.WithoutCancel(ctx), StreamRuntimeFailedNotification{
				TenantID: identity.TenantID, StreamSessionID: identity.BusinessSessionID,
				Generation: identity.Generation, Reason: string(executioncontract.ReasonExecutionFailed),
			})
			if err != nil && !errors.Is(err, ErrStreamCallbackRejected) {
				return err // a 409 is final: the stream is already terminal or stale
			}
		}
		if s.deps.Converger != nil {
			if err := s.convergeRecorded(ctx, identity); err != nil {
				return err
			}
		} else if err := s.deps.Terminals.MarkTerminalReconciled(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation, now); err != nil {
			return err
		}
		_, err := s.deps.Sessions.MergeRuntimeSessionMetadata(context.WithoutCancel(ctx), session.TenantID, session.StreamSessionID,
			map[string]any{executioncontract.MetaFailedNotified: identity.Generation})
		return err
	case stepFence:
		return s.fence(ctx, session, identity, st, class, now)
	}
	return fmt.Errorf("unknown supervisor step %q", step)
}

// fence hard-cancels a Runtime that still answers, then stops it. A Runtime that cannot be
// reached is retried with backoff and, after FenceMaxAttempts, marked lost (never silently).
func (s *FailureSupervisor) fence(ctx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, st *supervisorState, class executioncontract.FailureClass, now time.Time) error {
	d := st.Decision
	// Exhausted attempts are checked BEFORE repeating the side effect: a Stop that keeps crashing (and so
	// never returns a failure) must still reach abandonment instead of being invoked again forever.
	if d.Attempts[stepFence] >= s.cfg.FenceMaxAttempts {
		return s.fenceFailure(ctx, session, identity, d, errors.New("fence attempts exhausted"), now)
	}
	// Count the attempt and persist it BEFORE acting: a crash inside the stop still advances the bound.
	prev := st.clone()
	if d.Attempts == nil {
		d.Attempts, d.NextAt = map[string]int{}, map[string]time.Time{}
	}
	d.Attempts[stepFence]++
	if err := s.persist(ctx, session, prev, *st, nil); err != nil {
		return err
	}
	answering := class != executioncontract.FailureRuntimeLost
	if answering && liveExecutionPhase(executioncontract.Phase(st.LastPhase)) {
		_, _, err := s.deps.Fence.RequestSupervisorEnd(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation)
		switch {
		case err == nil, errors.Is(err, domain.ErrAIRuntimeInvalidTransition):
			// applied, replayed, or rejected (already ending or terminal): speech is fenced either way,
			// and a session without the rescue switch has no command to send.
		default:
			return s.fenceFailure(ctx, session, identity, d, err, now)
		}
	}
	done, wait, err := s.stopRuntime(ctx, identity)
	switch {
	case done:
		return nil
	case wait:
		return errStepWait
	}
	return s.fenceFailure(ctx, session, identity, d, err, now)
}

func (s *FailureSupervisor) fenceFailure(ctx context.Context, session *domain.AIRuntimeSession, identity executioncontract.Identity, d *supervisorDecision, cause error, now time.Time) error {
	if d.Attempts[stepFence] < s.cfg.FenceMaxAttempts {
		return cause
	}
	// The Runtime cannot be reached to be stopped. Retire the row so the scan stops revisiting a
	// session whose outcome is already durable, and say so loudly: the 018 lease is then the
	// Runtime-side fence.
	changed, err := s.deps.Sessions.MarkRuntimeSessionLost(ctx, identity.TenantID, identity.BusinessSessionID, identity.Generation, d.Class, now)
	if err != nil {
		return err
	}
	s.counters.fenceAbandoned.Add(1)
	s.logger.Error("failure supervisor abandoned the Runtime fence", "audit", "failure_supervisor", "outcome", "fence_abandoned",
		"stream_session_id", identity.BusinessSessionID, "generation", identity.Generation, "class", d.Class,
		"row_marked_lost", changed, "error_class", supervisorErrClass(cause))
	return nil
}
