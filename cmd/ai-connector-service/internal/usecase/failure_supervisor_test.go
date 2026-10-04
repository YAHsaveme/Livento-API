package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// ---- fakes (labeled doubles; the Postgres-backed path is tested in the repository package) ----

type supClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *supClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *supClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type supSessions struct {
	mu       sync.Mutex
	sessions map[string]*domain.AIRuntimeSession // by stream session id
	binding  map[string]string                   // stream session id -> business status
	lost     []string
	merges   int
	mergeErr error
}

func newSupSessions() *supSessions {
	return &supSessions{sessions: map[string]*domain.AIRuntimeSession{}, binding: map[string]string{}}
}

func deepMeta(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func (f *supSessions) add(s *domain.AIRuntimeSession) {
	f.mu.Lock()
	f.sessions[s.StreamSessionID] = s
	f.mu.Unlock()
}

func (f *supSessions) copyOf(s *domain.AIRuntimeSession) *domain.AIRuntimeSession {
	c := *s
	c.Metadata = deepMeta(s.Metadata)
	return &c
}

func (f *supSessions) ListActiveRuntimeSessionsAfter(_ context.Context, after string, limit int) ([]*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, s := range f.sessions {
		if s.Status == domain.AIRuntimeSessionStatusActive && s.ID > after {
			ids = append(ids, s.ID)
		}
	}
	sort.Strings(ids)
	var out []*domain.AIRuntimeSession
	for _, id := range ids {
		for _, s := range f.sessions {
			if s.ID == id && len(out) < limit {
				out = append(out, f.copyOf(s))
			}
		}
	}
	return out, nil
}

func (f *supSessions) MergeRuntimeSessionMetadata(_ context.Context, tenantID, streamSessionID string, patch map[string]any) (*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mergeErr != nil {
		return nil, f.mergeErr
	}
	f.merges++
	s, ok := f.sessions[streamSessionID]
	if !ok || s.TenantID != tenantID {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	for k, v := range deepMeta(patch) {
		s.Metadata[k] = v
	}
	return f.copyOf(s), nil
}

func (f *supSessions) GetRuntimeSession(_ context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[streamSessionID]
	if !ok || s.TenantID != tenantID {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	return f.copyOf(s), nil
}

func (f *supSessions) GetStreamBinding(_ context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status, ok := f.binding[streamSessionID]
	if !ok {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	return &domain.AIRuntimeStreamBinding{TenantID: tenantID, StreamSessionID: streamSessionID, StreamStatus: status, Platform: "facebook"}, nil
}

func (f *supSessions) MarkRuntimeSessionStatus(_ context.Context, tenantID, streamSessionID, status, lastError string, at time.Time) (*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[streamSessionID]
	if !ok || s.TenantID != tenantID {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	if status == domain.AIRuntimeSessionStatusFailed && s.Status == domain.AIRuntimeSessionStatusStarting {
		s.Status, s.LastError = status, lastError
		return f.copyOf(s), nil
	}
	if status == domain.AIRuntimeSessionStatusActive && s.Status == domain.AIRuntimeSessionStatusStopping {
		s.Status, s.LastError = status, lastError
		return f.copyOf(s), nil
	}
	return nil, domain.ErrAIRuntimeInvalidTransition
}

func (f *supSessions) MarkRuntimeSessionLost(_ context.Context, tenantID, streamSessionID, generation, lastError string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[streamSessionID]
	if !ok || s.TenantID != tenantID || s.Metadata["execution_generation"] != generation {
		return false, nil
	}
	if s.Status != domain.AIRuntimeSessionStatusActive && s.Status != domain.AIRuntimeSessionStatusStopping {
		return false, nil
	}
	s.Status, s.LastError = domain.AIRuntimeSessionStatusFailed, lastError
	f.lost = append(f.lost, streamSessionID)
	return true, nil
}

func (f *supSessions) ListStaleStartingRuntimeSessionsAfter(_ context.Context, olderThan time.Time, after string, limit int) ([]*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*domain.AIRuntimeSession
	for _, s := range f.sessions {
		if s.Status == domain.AIRuntimeSessionStatusStarting && s.UpdatedAt.Before(olderThan) && s.ID > after && len(out) < limit {
			out = append(out, f.copyOf(s))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *supSessions) status(streamSessionID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[streamSessionID].Status
}

func (f *supSessions) meta(streamSessionID, key string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[streamSessionID].Metadata[key]
}

type supExecution struct {
	mu    sync.Mutex
	read  func(ctx context.Context, tenantID, sessionID string) (executioncontract.State, error)
	calls int
}

func (f *supExecution) GetExecution(ctx context.Context, tenantID, sessionID string) (executioncontract.State, executioncontract.Capabilities, error) {
	f.mu.Lock()
	f.calls++
	read := f.read
	f.mu.Unlock()
	state, err := read(ctx, tenantID, sessionID)
	return state, executioncontract.Capabilities{}, err
}

type supFence struct {
	mu       sync.Mutex
	sessions *supSessions
	ends     int
	stops    int
	endErr   error
	stopErr  error
	onStop   func()
	stopHook func() error
}

func (f *supFence) RequestSupervisorEnd(_ context.Context, tenantID, sessionID, generation string) (executioncontract.CommandOutcome, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends++
	if f.endErr != nil {
		return executioncontract.CommandOutcome{}, false, f.endErr
	}
	return executioncontract.CommandOutcome{Status: "applied"}, false, nil
}

func (f *supFence) Stop(_ context.Context, tenantID, sessionID string) (*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	if f.onStop != nil {
		f.onStop()
	}
	if f.stopHook != nil {
		if err := f.stopHook(); err != nil {
			return nil, err
		}
	}
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	f.sessions.mu.Lock()
	defer f.sessions.mu.Unlock()
	s := f.sessions.sessions[sessionID]
	if s == nil || s.Status != domain.AIRuntimeSessionStatusActive {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	s.Status = domain.AIRuntimeSessionStatusStopped
	return f.sessions.copyOf(s), nil
}

type supTerminals struct {
	mu         sync.Mutex
	records    map[string]*domain.StoredTerminal
	recordErr  error
	recordCall int
	reconciled map[string]time.Time
	reconErr   error
	getErr     error
}

func newSupTerminals() *supTerminals {
	return &supTerminals{records: map[string]*domain.StoredTerminal{}, reconciled: map[string]time.Time{}}
}

func tkey(t, s, g string) string { return t + "|" + s + "|" + g }

func (f *supTerminals) RecordTerminal(_ context.Context, rec executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordCall++
	if f.recordErr != nil {
		return domain.TerminalRecordResult{}, f.recordErr
	}
	k := tkey(rec.Identity.TenantID, rec.Identity.BusinessSessionID, rec.Identity.Generation)
	existing := f.records[k]
	if existing == nil {
		f.records[k] = &domain.StoredTerminal{TerminalRecord: rec, ReceivedAt: time.Now()}
		return domain.TerminalRecordResult{Status: "created", Record: *f.records[k]}, nil
	}
	d := executioncontract.ReduceTerminal(&existing.TerminalRecord, rec)
	if d.Action == executioncontract.TerminalReplay {
		return domain.TerminalRecordResult{Status: "replayed", Record: *existing}, nil
	}
	return domain.TerminalRecordResult{}, &domain.TerminalRejection{Reason: d.Reason, Audit: d.Audit, Existing: *existing}
}

func (f *supTerminals) GetTerminal(_ context.Context, tenantID, sessionID, generation string) (*domain.StoredTerminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	if r := f.records[tkey(tenantID, sessionID, generation)]; r != nil {
		c := *r
		return &c, nil
	}
	return nil, domain.ErrTerminalNotFound
}

func (f *supTerminals) LatestTerminal(ctx context.Context, tenantID, sessionID string) (*domain.StoredTerminal, error) {
	return nil, domain.ErrTerminalNotFound
}

func (f *supTerminals) MarkTerminalReconciled(_ context.Context, tenantID, sessionID, generation string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reconErr != nil {
		return f.reconErr
	}
	k := tkey(tenantID, sessionID, generation)
	if _, ok := f.reconciled[k]; !ok {
		f.reconciled[k] = at
	}
	return nil
}

func (f *supTerminals) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.records) }

type supNotifier struct {
	mu    sync.Mutex
	calls []StreamRuntimeFailedNotification
	err   error
}

func (f *supNotifier) MarkRuntimeFailed(_ context.Context, req StreamRuntimeFailedNotification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	return f.err
}

func (f *supNotifier) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type supObserver struct {
	mu      sync.Mutex
	stopped []string
}

func (o *supObserver) Start(*domain.AIRuntimeSession) {}
func (o *supObserver) Stop(id string)                 { o.mu.Lock(); o.stopped = append(o.stopped, id); o.mu.Unlock() }

type supLease struct {
	expiry time.Time
	ok     bool
}

func (l supLease) LeaseExpiry(executioncontract.Identity) (time.Time, bool) { return l.expiry, l.ok }

type supLiveness struct {
	mu    sync.Mutex
	times []time.Time
	err   error
}

func (l *supLiveness) RecordLiveness(_ context.Context, _ executioncontract.Identity, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	l.times = append(l.times, at)
	return nil
}

type supLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *supLogBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *supLogBuf) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

type supRig struct {
	t         *testing.T
	clock     *supClock
	sessions  *supSessions
	exec      *supExecution
	fence     *supFence
	terminals *supTerminals
	notifier  *supNotifier
	observer  *supObserver
	logs      *supLogBuf
	cfg       FailureSupervisorConfig
	deps      FailureSupervisorDeps
	sup       *FailureSupervisor
	id        executioncontract.Identity
}

const (
	supTenant  = "11111111-1111-1111-1111-111111111111"
	supStream  = "22222222-2222-2222-2222-222222222222"
	supRuntime = "rt-1"
	supGen     = "gen-1"
)

func healthyState(phase executioncontract.Phase) executioncontract.State {
	healthy := true
	return executioncontract.State{Identity: executioncontract.Identity{TenantID: supTenant, BusinessSessionID: supStream, RuntimeSessionID: supRuntime, Generation: supGen},
		Phase: phase, Sequence: 7, Healthy: &healthy, FirstBroadcast: true}
}

func newSupRig(t *testing.T) *supRig {
	t.Helper()
	r := &supRig{t: t, clock: &supClock{t: time.Date(2026, 10, 3, 10, 0, 0, 0, time.UTC)}, sessions: newSupSessions(),
		exec: &supExecution{}, terminals: newSupTerminals(), notifier: &supNotifier{}, observer: &supObserver{}, logs: &supLogBuf{}}
	r.fence = &supFence{sessions: r.sessions}
	r.id = executioncontract.Identity{TenantID: supTenant, BusinessSessionID: supStream, RuntimeSessionID: supRuntime, Generation: supGen}
	r.sessions.add(&domain.AIRuntimeSession{ID: "00000000-0000-0000-0000-000000000001", TenantID: supTenant, StreamSessionID: supStream,
		RuntimeSessionID: supRuntime, Status: domain.AIRuntimeSessionStatusActive, CreatedAt: r.clock.now(), UpdatedAt: r.clock.now(),
		Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": supGen}})
	r.sessions.binding[supStream] = "live"
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return healthyState(executioncontract.Selling), nil
	}
	r.cfg = FailureSupervisorConfig{Interval: time.Second, RuntimeLostGrace: 90 * time.Second, RuntimeTerminalGrace: 120 * time.Second,
		UnhealthyGrace: 120 * time.Second, LeaseBackstopGrace: 60 * time.Second, OrphanGrace: 120 * time.Second, StartingMax: 15 * time.Minute,
		LivenessWriteInterval: 30 * time.Second, FenceMaxAttempts: 3, NotifyMaxAttempts: 3, BackoffBase: 5 * time.Second, BackoffCap: time.Minute,
		StuckLogInterval: time.Minute, ReadTimeout: 200 * time.Millisecond}
	r.deps = FailureSupervisorDeps{Sessions: r.sessions, Execution: r.exec, Fence: r.fence, Terminals: r.terminals, Notifier: r.notifier,
		Observer: r.observer, Clock: r.clock.now, Logger: slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	r.build()
	return r
}

func (r *supRig) build() {
	sup, err := NewFailureSupervisor(r.cfg, r.deps)
	if err != nil {
		r.t.Fatal(err)
	}
	r.sup = sup
}

func (r *supRig) scan() {
	r.t.Helper()
	if err := r.sup.Scan(context.Background()); err != nil {
		r.t.Fatalf("scan: %v", err)
	}
}

func (r *supRig) unreachable() {
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return executioncontract.State{}, fmt.Errorf("%w: connection refused", domain.ErrAIRuntimeUnavailable)
	}
	r.exec.mu.Unlock()
}

func (r *supRig) answers(f func() executioncontract.State) {
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) { return f(), nil }
	r.exec.mu.Unlock()
}

func (r *supRig) record() *domain.StoredTerminal {
	rec, err := r.terminals.GetTerminal(context.Background(), supTenant, supStream, supGen)
	if err != nil {
		return nil
	}
	return rec
}

// ---- F1: runtime lost ----

func TestRuntimeLostDecidesOnlyAfterTheDurableGrace(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	if r.record() != nil || r.notifier.n() != 0 || r.fence.stops != 0 {
		t.Fatal("a first unreachable read must not decide anything")
	}
	if r.sessions.meta(supStream, supervisorMetaKey) == nil {
		t.Fatal("the first-seen time must be durable")
	}
	r.clock.advance(89 * time.Second)
	r.scan()
	if r.record() != nil {
		t.Fatal("inside the grace there is still no decision")
	}
	r.clock.advance(2 * time.Second)
	r.scan()
	rec := r.record()
	if rec == nil {
		t.Fatal("after the grace a failed record must exist")
	}
	if rec.Source != executioncontract.SourceAPISupervisor || rec.TerminalPhase != executioncontract.Failed || rec.FailureClass == nil || *rec.FailureClass != executioncontract.FailureRuntimeLost {
		t.Fatalf("record = %+v", rec.TerminalRecord)
	}
	if rec.BusinessOutcome != executioncontract.OutcomeFailed || rec.ReasonCode != executioncontract.ReasonExecutionFailed {
		t.Fatalf("outcome = %s reason = %s", rec.BusinessOutcome, rec.ReasonCode)
	}
	if r.notifier.n() != 1 || r.notifier.calls[0].Reason != "execution_failed" || r.notifier.calls[0].Generation != supGen {
		t.Fatalf("business callback = %+v", r.notifier.calls)
	}
	if r.sessions.meta(supStream, executioncontract.MetaTerminalPhase) != "failed" || r.sessions.meta(supStream, executioncontract.MetaTerminalGeneration) != supGen {
		t.Fatal("API-held terminal evidence for the current generation must be written")
	}
	if r.fence.ends != 0 {
		t.Fatal("a lost Runtime cannot take a command: only Stop is attempted")
	}
	if r.fence.stops != 1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatalf("stops=%d status=%s", r.fence.stops, r.sessions.status(supStream))
	}
	if len(r.observer.stopped) == 0 {
		t.Fatal("the lease loop must be stopped")
	}
	if _, ok := r.terminals.reconciled[tkey(supTenant, supStream, supGen)]; !ok {
		t.Fatal("reconciled_at must be set once the business callback was handled")
	}
	h := r.sup.Health()
	if h.Decisions["runtime_lost"] != 1 || h.TerminalsWritten != 1 {
		t.Fatalf("counters = %+v", h)
	}
}

func TestRuntimeRecoveringInsideTheGraceClearsTheFault(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	r.clock.advance(60 * time.Second)
	r.answers(func() executioncontract.State { return healthyState(executioncontract.Selling) })
	r.scan()
	r.unreachable()
	r.clock.advance(60 * time.Second)
	r.scan() // a NEW unreachable period: the old first-seen time must not carry over
	r.clock.advance(60 * time.Second)
	r.scan()
	if r.record() != nil || r.notifier.n() != 0 {
		t.Fatal("two short outages must not add up to a failure")
	}
}

func TestOnlyDefiniteUnreachableCountsAnUnreadableAnswerProvesNothing(t *testing.T) {
	r := newSupRig(t)
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return executioncontract.State{}, &AIRuntimeHTTPError{StatusCode: 503, Detail: "not ready"}
	}
	r.exec.mu.Unlock()
	for range 5 {
		r.scan()
		r.clock.advance(60 * time.Second)
	}
	if r.record() != nil || r.sessions.meta(supStream, supervisorMetaKey) != nil && strings.Contains(fmt.Sprint(r.sessions.meta(supStream, supervisorMetaKey)), "runtime_lost") {
		t.Fatal("a 503 is a healthy but not-ready Runtime: never a lost one")
	}
	for _, code := range []int{404, 502, 504} {
		r2 := newSupRig(t)
		c := code
		r2.exec.mu.Lock()
		r2.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
			return executioncontract.State{}, &AIRuntimeHTTPError{StatusCode: c}
		}
		r2.exec.mu.Unlock()
		r2.scan()
		r2.clock.advance(100 * time.Second)
		r2.scan()
		if r2.record() == nil {
			t.Fatalf("HTTP %d is a definite no-answer and must be decided after the grace", code)
		}
	}
}

func TestSupervisorOwnReadTimeoutCountsAsUnreachableButShutdownDoesNot(t *testing.T) {
	r := newSupRig(t)
	r.exec.mu.Lock()
	r.exec.read = func(ctx context.Context, _, _ string) (executioncontract.State, error) {
		<-ctx.Done() // a black-holed host: nothing ever answers
		return executioncontract.State{}, ctx.Err()
	}
	r.exec.mu.Unlock()
	r.scan()
	r.clock.advance(100 * time.Second)
	r.scan()
	if r.record() == nil {
		t.Fatal("a hung Runtime that never answers must be declared lost after the grace")
	}
	// shutdown: the parent context is cancelled while the read is in flight
	r2 := newSupRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r2.exec.mu.Lock()
	r2.exec.read = func(c context.Context, _, _ string) (executioncontract.State, error) {
		cancel()
		<-c.Done()
		return executioncontract.State{}, c.Err()
	}
	r2.exec.mu.Unlock()
	_ = r2.sup.Scan(ctx)
	if m := r2.sessions.meta(supStream, supervisorMetaKey); m != nil && strings.Contains(fmt.Sprint(m), "runtime_lost") {
		t.Fatal("a cancelled caller proves nothing about the Runtime")
	}
}

func TestStaleGenerationAnswerIsNotThisExecutionsFault(t *testing.T) {
	r := newSupRig(t)
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return executioncontract.State{}, fmt.Errorf("%w: stale execution generation", domain.ErrAIRuntimeInvalidTransition)
	}
	r.exec.mu.Unlock()
	r.scan()
	r.clock.advance(10 * time.Minute)
	r.scan()
	if r.record() != nil {
		t.Fatal("a Runtime serving another generation must never fail this one")
	}
}

func TestOldGenerationStateIsDroppedNotInherited(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	r.sessions.mu.Lock()
	r.sessions.sessions[supStream].Metadata["execution_generation"] = "gen-2"
	r.sessions.mu.Unlock()
	r.clock.advance(10 * time.Minute)
	r.scan() // gen-2 starts its own first-seen time
	if r.record() != nil {
		t.Fatal("a newer generation must not inherit the older fault")
	}
}

// ---- F2/F3/F4: a Runtime that answers ----

func TestRuntimeFailedPhaseWaitsForItsOwnRecordThenBackstops(t *testing.T) {
	r := newSupRig(t)
	r.answers(func() executioncontract.State { return healthyState(executioncontract.Failed) })
	r.scan()
	r.clock.advance(60 * time.Second)
	r.scan()
	if r.record() != nil {
		t.Fatal("inside RuntimeTerminalGrace the Runtime's own record has priority")
	}
	// the Runtime's own record arrives: the supervisor adds nothing
	class := executioncontract.FailureControlLost
	rt := executioncontract.TerminalRecord{Identity: r.id, TerminalPhase: executioncontract.Failed, ReasonCode: executioncontract.ReasonExecutionFailed,
		FailureClass: &class, BusinessOutcome: executioncontract.OutcomeFailed, Source: executioncontract.SourceRuntime,
		TerminalAt: r.clock.now(), RecordedAt: r.clock.now(), Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := r.terminals.RecordTerminal(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(5 * time.Minute)
	r.scan()
	if r.sup.Health().Decisions["runtime_error"] != 0 || r.terminals.count() != 1 {
		t.Fatal("a Runtime-sourced record must not be duplicated by the supervisor")
	}
	// without a record the backstop writes runtime_error
	r2 := newSupRig(t)
	r2.answers(func() executioncontract.State { return healthyState(executioncontract.Failed) })
	r2.scan()
	r2.clock.advance(121 * time.Second)
	r2.scan()
	rec := r2.record()
	if rec == nil || *rec.FailureClass != executioncontract.FailureRuntimeError || rec.Source != executioncontract.SourceAPISupervisor {
		t.Fatalf("backstop record = %+v", rec)
	}
}

func TestPersistentUnhealthyFailsButRecoveryClears(t *testing.T) {
	r := newSupRig(t)
	bad := false
	r.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Selling)
		h := !bad
		s.Healthy = &h
		return s
	})
	bad = true
	r.scan()
	r.clock.advance(100 * time.Second)
	r.scan()
	bad = false
	r.scan() // recovered inside the grace
	bad = true
	r.clock.advance(100 * time.Second)
	r.scan() // a new unhealthy period starts here
	r.clock.advance(100 * time.Second)
	r.scan()
	if r.record() != nil {
		t.Fatal("a recovered Runtime restarts the grace")
	}
	r.clock.advance(30 * time.Second)
	r.scan()
	rec := r.record()
	if rec == nil || *rec.FailureClass != executioncontract.FailureRuntimeError {
		t.Fatalf("persistent unhealthy must fail as runtime_error: %+v", rec)
	}
	if r.fence.ends != 1 {
		t.Fatalf("an answering live Runtime must be fenced exactly once, got %d", r.fence.ends)
	}
	if r.terminals.recordCall != 1 {
		t.Fatalf("recordCall = %d", r.terminals.recordCall)
	}
}

func TestLeaseBackstopFailsControlLostOnlyWhileWarmingOrSelling(t *testing.T) {
	for _, phase := range []executioncontract.Phase{executioncontract.Selling, executioncontract.Warming} {
		r := newSupRig(t)
		r.deps.Lease = supLease{expiry: r.clock.now().Add(-1 * time.Second), ok: true}
		r.build()
		p := phase
		r.answers(func() executioncontract.State { return healthyState(p) })
		r.scan()
		r.clock.advance(61 * time.Second)
		r.scan()
		rec := r.record()
		if rec == nil || *rec.FailureClass != executioncontract.FailureControlLost {
			t.Fatalf("%s: backstop record = %+v", phase, rec)
		}
	}
	for _, phase := range []executioncontract.Phase{executioncontract.Closing, executioncontract.Ending} {
		r := newSupRig(t)
		r.deps.Lease = supLease{expiry: r.clock.now().Add(-time.Hour), ok: true}
		r.build()
		p := phase
		r.answers(func() executioncontract.State { return healthyState(p) })
		r.scan()
		r.clock.advance(10 * time.Minute)
		r.scan()
		if r.record() != nil {
			t.Fatalf("%s: the final lease covers closing; no backstop", phase)
		}
	}
	r := newSupRig(t) // enforcement off: no lease view, never a backstop
	r.scan()
	r.clock.advance(time.Hour)
	r.scan()
	if r.record() != nil {
		t.Fatal("no lease view, no control_lost")
	}
}

func TestEndedExecutionIsNeverAFailure(t *testing.T) {
	r := newSupRig(t)
	r.answers(func() executioncontract.State { return healthyState(executioncontract.Ended) })
	for range 4 {
		r.scan()
		r.clock.advance(5 * time.Minute)
	}
	if r.record() != nil || r.notifier.n() != 0 || r.fence.stops != 0 {
		t.Fatal("the supervisor handles failures only; it never maps ENDED")
	}
}

// ---- precedence and adoption ----

func TestExistingEndedOutcomeIsAdoptedNeverRewritten(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	ended := executioncontract.TerminalRecord{Identity: r.id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceRuntime, TerminalAt: r.clock.now(), RecordedAt: r.clock.now(),
		Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := r.terminals.RecordTerminal(context.Background(), ended); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(2 * time.Minute)
	r.scan()
	rec := r.record()
	if rec.BusinessOutcome != executioncontract.OutcomeEnded || rec.Source != executioncontract.SourceRuntime {
		t.Fatalf("ENDED must stay ENDED: %+v", rec.TerminalRecord)
	}
	if r.notifier.n() != 0 || r.fence.ends != 0 || r.fence.stops != 0 {
		t.Fatal("an adopted non-failed outcome means no business failure and no fence")
	}
	if r.sup.Health().AdoptedExisting != 1 {
		t.Fatalf("health = %+v", r.sup.Health())
	}
	before := r.terminals.recordCall
	r.scan()
	r.scan()
	if r.terminals.recordCall != before {
		t.Fatal("a finished decision must not be retried every scan")
	}
}

func TestExistingFailedRuntimeRecordIsAdoptedAndTheRestStillApplies(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	class := executioncontract.FailureControlLost
	rt := executioncontract.TerminalRecord{Identity: r.id, TerminalPhase: executioncontract.Failed, ReasonCode: executioncontract.ReasonExecutionFailed,
		FailureClass: &class, BusinessOutcome: executioncontract.OutcomeFailed, Source: executioncontract.SourceRuntime,
		TerminalAt: r.clock.now(), RecordedAt: r.clock.now(), Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := r.terminals.RecordTerminal(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(2 * time.Minute)
	r.scan()
	if r.terminals.count() != 1 || r.record().Source != executioncontract.SourceRuntime {
		t.Fatal("the Runtime's FAILED record stays the one record")
	}
	if r.notifier.n() != 1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatalf("the business failure and the stop must still happen: notify=%d status=%s", r.notifier.n(), r.sessions.status(supStream))
	}
}

func TestStaleMappingEndsTheDecisionWithoutActing(t *testing.T) {
	r := newSupRig(t)
	r.terminals.recordErr = domain.ErrTerminalStaleGeneration
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	r.scan()
	if r.notifier.n() != 0 || r.fence.stops != 0 {
		t.Fatal("a stale-generation refusal must not fail the business stream or stop anything")
	}
	c := r.terminals.recordCall
	r.scan()
	if r.terminals.recordCall != c {
		t.Fatal("a stale decision is finished, not retried")
	}
}

// ---- retry, restart, idempotence ----

func TestRestartResumesAtTheFirstIncompleteStepWithoutASecondEffect(t *testing.T) {
	r := newSupRig(t)
	r.notifier.err = errors.New("stream-service down")
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	r.scan() // record + evidence + lease done; notify fails
	if r.terminals.count() != 1 || r.notifier.n() != 1 || r.fence.stops != 0 {
		t.Fatalf("records=%d notify=%d stops=%d", r.terminals.count(), r.notifier.n(), r.fence.stops)
	}
	// the process restarts: a new supervisor over the same durable stores
	r.notifier.err = nil
	r.build()
	r.clock.advance(time.Minute)
	r.scan()
	if r.terminals.recordCall != 1 {
		t.Fatalf("the record step must not be repeated after a restart (calls=%d)", r.terminals.recordCall)
	}
	if r.notifier.n() != 2 || r.fence.stops != 1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatalf("notify=%d stops=%d status=%s", r.notifier.n(), r.fence.stops, r.sessions.status(supStream))
	}
	n := r.notifier.n()
	r.scan()
	r.scan()
	if r.notifier.n() != n || r.terminals.count() != 1 {
		t.Fatal("a finished session produces no further effects")
	}
}

func TestTwoSupervisorsAreSafe(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	other, err := NewFailureSupervisor(r.cfg, r.deps)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, s := range []*FailureSupervisor{r.sup, other} {
		wg.Add(1)
		go func() { defer wg.Done(); _ = s.Scan(context.Background()) }()
	}
	wg.Wait()
	if r.terminals.count() != 1 {
		t.Fatalf("records = %d", r.terminals.count())
	}
	if r.record().RecordHash == "" || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatal("the session must be retired exactly once")
	}
}

func TestNotifyRejectedIsFinalButAnyOtherErrorBacksOff(t *testing.T) {
	r := newSupRig(t)
	r.notifier.err = ErrStreamCallbackRejected
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	r.scan()
	if r.notifier.n() != 1 || r.fence.stops != 1 {
		t.Fatalf("409 is final and the fence must still run: notify=%d stops=%d", r.notifier.n(), r.fence.stops)
	}
	r2 := newSupRig(t)
	r2.notifier.err = errors.New("boom")
	r2.unreachable()
	r2.scan()
	r2.clock.advance(2 * time.Minute)
	r2.scan()
	calls := r2.notifier.n()
	r2.scan() // inside the backoff window: no new attempt
	if r2.notifier.n() != calls {
		t.Fatal("a failed step must back off, not retry every scan")
	}
	r2.clock.advance(10 * time.Second)
	r2.scan()
	if r2.notifier.n() != calls+1 {
		t.Fatalf("after the backoff the step is retried: %d vs %d", r2.notifier.n(), calls+1)
	}
}

func TestStuckNotifyIsLoudCountedAndNeverAbandoned(t *testing.T) {
	r := newSupRig(t)
	r.notifier.err = errors.New("boom")
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	for range 8 {
		r.scan()
		r.clock.advance(2 * time.Minute)
	}
	if !strings.Contains(r.logs.String(), "outcome=stuck") || !strings.Contains(r.logs.String(), "level=ERROR") {
		t.Fatalf("a stuck step must log at ERROR with outcome=stuck:\n%s", r.logs.String())
	}
	h := r.sup.Health()
	if h.StuckSessions != 1 || h.NotifyFailed < 3 {
		t.Fatalf("health = %+v", h)
	}
	if strings.Contains(strings.ToLower(r.logs.String()), "secret") {
		t.Fatal("logs must not carry secrets")
	}
	n := r.notifier.n()
	r.notifier.err = nil
	r.clock.advance(5 * time.Minute)
	r.scan()
	if r.notifier.n() != n+1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatal("a stuck step is retried at the cap interval and completes when the dependency returns")
	}
}

func TestFenceThatNeverReachesTheRuntimeIsAbandonedLoudly(t *testing.T) {
	r := newSupRig(t)
	r.fence.stopErr = fmt.Errorf("%w: refused", domain.ErrAIRuntimeUnavailable)
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	for range 6 {
		r.scan()
		r.clock.advance(2 * time.Minute)
	}
	if len(r.sessions.lost) != 1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusFailed {
		t.Fatalf("lost=%v status=%s", r.sessions.lost, r.sessions.status(supStream))
	}
	if r.fence.stops != 3 {
		t.Fatalf("stops = %d, want exactly FenceMaxAttempts", r.fence.stops)
	}
	if !strings.Contains(r.logs.String(), "outcome=fence_abandoned") {
		t.Fatal("abandoning the fence must be an ERROR line")
	}
	h := r.sup.Health()
	if h.FenceAbandoned != 1 || h.FenceFailed < 2 {
		t.Fatalf("health = %+v", h)
	}
}

func TestFenceCommandOnlyForAnsweringLivePhasesAndNeverCouplesBusinessState(t *testing.T) {
	r := newSupRig(t)
	bad := false
	r.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Closing)
		s.Healthy = &bad
		return s
	})
	r.scan()
	r.clock.advance(3 * time.Minute)
	r.scan()
	if r.fence.ends != 1 {
		t.Fatalf("closing is a live phase: ends=%d", r.fence.ends)
	}
	// pre-live phases have no speech to cancel: Stop only
	r2 := newSupRig(t)
	r2.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Ready)
		s.Healthy = &bad
		return s
	})
	r2.scan()
	r2.clock.advance(3 * time.Minute)
	r2.scan()
	if r2.fence.ends != 0 || r2.fence.stops != 1 {
		t.Fatalf("pre-live: ends=%d stops=%d", r2.fence.ends, r2.fence.stops)
	}
	// a session without the rescue switch rejects the command: the fence proceeds to Stop
	r3 := newSupRig(t)
	r3.fence.endErr = fmt.Errorf("%w: rescue commands are not enabled for this session", domain.ErrAIRuntimeInvalidTransition)
	r3.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Selling)
		s.Healthy = &bad
		return s
	})
	r3.scan()
	r3.clock.advance(3 * time.Minute)
	r3.scan()
	if r3.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatal("a missing rescue switch must not block the stop")
	}
}

// ---- liveness ----

func TestLivenessIsThrottledAndAFailureNeverBlocksSupervision(t *testing.T) {
	r := newSupRig(t)
	live := &supLiveness{}
	r.deps.Liveness = live
	r.build()
	r.scan()
	r.scan() // inside the interval: no second write
	if len(live.times) != 1 {
		t.Fatalf("writes = %d", len(live.times))
	}
	r.clock.advance(31 * time.Second)
	r.scan()
	if len(live.times) != 2 {
		t.Fatalf("writes = %d", len(live.times))
	}
	live.err = errors.New("usage-service down")
	r.clock.advance(31 * time.Second)
	r.scan()
	if r.sup.Health().LivenessWriteError != 1 {
		t.Fatalf("health = %+v", r.sup.Health())
	}
	r.unreachable()
	r.scan()
	r.clock.advance(2 * time.Minute)
	r.scan()
	if r.record() == nil {
		t.Fatal("a broken liveness write must not stop failure detection")
	}
}

func TestNoLivenessWhenNotLiveOrUnhealthy(t *testing.T) {
	r := newSupRig(t)
	live := &supLiveness{}
	r.deps.Liveness = live
	r.build()
	r.answers(func() executioncontract.State { return healthyState(executioncontract.Ready) })
	r.scan()
	bad := false
	r.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Selling)
		s.Healthy = &bad
		return s
	})
	r.clock.advance(time.Minute)
	r.scan()
	if len(live.times) != 0 {
		t.Fatal("liveness is a positive observation: only a live phase with healthy != false")
	}
}

// ---- orphan and stale starting ----

func TestOrphanActiveRuntimeForTerminalBusinessSessionIsStoppedAfterGrace(t *testing.T) {
	r := newSupRig(t)
	r.sessions.binding[supStream] = "ended" // an ended outcome has no failure to record; a ghost runtime is only stopped
	r.scan()
	if r.fence.stops != 0 {
		t.Fatal("inside the grace nothing is stopped")
	}
	r.clock.advance(121 * time.Second)
	r.scan()
	if r.fence.stops != 1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped || r.terminals.count() != 0 {
		t.Fatalf("stops=%d status=%s records=%d", r.fence.stops, r.sessions.status(supStream), r.terminals.count())
	}
	if r.sup.Health().OrphansStopped != 1 {
		t.Fatalf("health = %+v", r.sup.Health())
	}
	// a live business session is never an orphan
	r2 := newSupRig(t)
	r2.scan()
	r2.clock.advance(time.Hour)
	r2.scan()
	if r2.fence.stops != 0 {
		t.Fatal("a live session is not an orphan")
	}
}

func TestStaleStartingRowIsFailedAndTheStreamNotified(t *testing.T) {
	r := newSupRig(t)
	r.sessions.add(&domain.AIRuntimeSession{ID: "00000000-0000-0000-0000-000000000002", TenantID: supTenant, StreamSessionID: "33333333-3333-3333-3333-333333333333",
		Status: domain.AIRuntimeSessionStatusStarting, UpdatedAt: r.clock.now().Add(-20 * time.Minute), Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": "g9"}})
	r.sessions.add(&domain.AIRuntimeSession{ID: "00000000-0000-0000-0000-000000000003", TenantID: supTenant, StreamSessionID: "44444444-4444-4444-4444-444444444444",
		Status: domain.AIRuntimeSessionStatusStarting, UpdatedAt: r.clock.now().Add(-5 * time.Minute), Metadata: map[string]any{}})
	r.scan()
	if r.sessions.status("33333333-3333-3333-3333-333333333333") != domain.AIRuntimeSessionStatusFailed {
		t.Fatal("a row stuck starting past StartingMax must be failed")
	}
	if r.sessions.status("44444444-4444-4444-4444-444444444444") != domain.AIRuntimeSessionStatusStarting {
		t.Fatal("a recent starting row must be left alone")
	}
	if r.notifier.n() != 1 || r.notifier.calls[0].Generation != "g9" || r.notifier.calls[0].StreamSessionID != "33333333-3333-3333-3333-333333333333" {
		t.Fatalf("notify = %+v", r.notifier.calls)
	}
	r.scan()
	if r.notifier.n() != 1 {
		t.Fatal("the failure of a starting row happens once")
	}
}

// ---- construction, scale and health ----

func TestNewFailureSupervisorFailsClosedWithoutItsRequiredPorts(t *testing.T) {
	r := newSupRig(t)
	for name, mutate := range map[string]func(*FailureSupervisorDeps){
		"sessions":  func(d *FailureSupervisorDeps) { d.Sessions = nil },
		"execution": func(d *FailureSupervisorDeps) { d.Execution = nil },
		"fence":     func(d *FailureSupervisorDeps) { d.Fence = nil },
		"terminals": func(d *FailureSupervisorDeps) { d.Terminals = nil },
	} {
		deps := r.deps
		mutate(&deps)
		if _, err := NewFailureSupervisor(r.cfg, deps); err == nil {
			t.Fatalf("%s: a missing required port must fail closed", name)
		}
	}
}

func TestNonP0SessionsAreIgnored(t *testing.T) {
	r := newSupRig(t)
	r.sessions.mu.Lock()
	delete(r.sessions.sessions[supStream].Metadata, "execution_contract")
	r.sessions.mu.Unlock()
	r.unreachable()
	r.scan()
	r.clock.advance(time.Hour)
	r.scan()
	if r.exec.calls != 0 || r.record() != nil {
		t.Fatal("a legacy session has no execution to supervise")
	}
}

func TestManySessionsAreExaminedWithBoundedConcurrency(t *testing.T) {
	r := newSupRig(t)
	r.cfg.Concurrency, r.cfg.PageSize = 3, 4
	r.build()
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("00000000-0000-0000-0000-0000000001%02d", i)
		stream := fmt.Sprintf("55555555-5555-5555-5555-5555555555%02d", i)
		r.sessions.add(&domain.AIRuntimeSession{ID: id, TenantID: supTenant, StreamSessionID: stream, RuntimeSessionID: "rt-" + stream, Status: domain.AIRuntimeSessionStatusActive,
			Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": "g"}})
		r.sessions.binding[stream] = "live"
	}
	var mu sync.Mutex
	inflight, peak := 0, 0
	r.exec.mu.Lock()
	r.exec.read = func(_ context.Context, tenant, session string) (executioncontract.State, error) {
		mu.Lock()
		inflight++
		peak = max(peak, inflight)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		inflight--
		mu.Unlock()
		st := healthyState(executioncontract.Selling)
		st.Identity = executioncontract.Identity{TenantID: tenant, BusinessSessionID: session, RuntimeSessionID: "rt-" + session, Generation: "g"}
		if session == supStream {
			st.Identity = r.id
		}
		return st, nil
	}
	r.exec.mu.Unlock()
	r.scan()
	if peak > 3 {
		t.Fatalf("concurrency exceeded its bound: %d", peak)
	}
	if r.sup.Health().SessionsChecked != 21 {
		t.Fatalf("checked = %d", r.sup.Health().SessionsChecked)
	}
}

func TestHealthSnapshotIsStableAndCarriesNoSecrets(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	h := r.sup.Health()
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if h.Scans != 1 || h.LastScanAt == nil || h.FaultsOpen["runtime_lost"] != 1 {
		t.Fatalf("health = %s", b)
	}
	for _, bad := range []string{"secret", "token", "http"} {
		if strings.Contains(strings.ToLower(string(b)), bad) {
			t.Fatalf("health must not carry %q: %s", bad, b)
		}
	}
}

func (f *supSessions) ListStaleStoppingRuntimeSessionsAfter(_ context.Context, olderThan time.Time, after string, limit int) ([]*domain.AIRuntimeSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*domain.AIRuntimeSession
	for _, s := range f.sessions {
		if s.Status == domain.AIRuntimeSessionStatusStopping && s.UpdatedAt.Before(olderThan) && s.ID > after && len(out) < limit {
			out = append(out, f.copyOf(s))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
