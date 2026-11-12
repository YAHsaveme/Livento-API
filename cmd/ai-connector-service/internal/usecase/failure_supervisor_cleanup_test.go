package usecase

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"sync"
	"testing"
	"time"
)

type blockedCleanupMedia struct {
	entered chan struct{}
	once    sync.Once
}

func (m *blockedCleanupMedia) MediaHealth(ctx context.Context, _ executioncontract.Identity) (MediaHealth, error) {
	m.once.Do(func() { close(m.entered) })
	<-ctx.Done()
	return MediaHealth{}, ctx.Err()
}

func TestHistoricalCleanupCannotDelayActiveRuntimeLostDecision(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.cfg.Interval = 5 * time.Millisecond
	r.cfg.ReadTimeout = time.Second
	retired := *r.sessions.sessions[supStream]
	// Historical and active rows are independent database snapshots. A struct
	// copy alone aliases Metadata and races with active reconciliation writes.
	retired.Metadata = deepMeta(retired.Metadata)
	retired.ID = "00000000-0000-0000-0000-000000000009"
	retired.StreamSessionID = "33333333-3333-3333-3333-333333333333"
	retired.RuntimeSessionID = "retired-runtime"
	retired.Status = domain.AIRuntimeSessionStatusFailed
	id, err := executionIdentity(&retired)
	if err != nil {
		t.Fatal(err)
	}
	record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
	r.terminals.records[tkey(id.TenantID, id.BusinessSessionID, id.Generation)] = &domain.StoredTerminal{TerminalRecord: record}
	media := &blockedCleanupMedia{entered: make(chan struct{})}
	r.deps.CleanupSessions = &cleanupPage{session: &retired}
	r.deps.CleanupTerminals = &cleanupWrites{}
	r.deps.Media = media
	r.build()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.sup.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-media.entered:
	case <-time.After(time.Second):
		t.Fatal("cleanup worker did not begin")
	}
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		r.exec.mu.Lock()
		n := r.exec.calls
		r.exec.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	r.clock.advance(91 * time.Second)
	until = time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(until) {
		if terminal := r.record(); terminal != nil && terminal.FailureClass != nil && *terminal.FailureClass == executioncontract.FailureRuntimeLost {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("retired media timeout delayed active Runtime-lost reconciliation")
}

type cleanupPage struct {
	session *domain.AIRuntimeSession
	calls   int
}

type countingCleanupMedia struct {
	calls       int
	observation MediaHealth
}

func (m *countingCleanupMedia) MediaHealth(context.Context, executioncontract.Identity) (MediaHealth, error) {
	m.calls++
	return m.observation, nil
}

func TestCleanupUnknownBackoffRetainsPendingGaugeAndLaterRecovery(t *testing.T) {
	r := newSupRig(t)
	session := r.sessions.sessions[supStream]
	session.Status = domain.AIRuntimeSessionStatusFailed
	record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: r.id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
	r.terminals.records[tkey(supTenant, supStream, supGen)] = &domain.StoredTerminal{TerminalRecord: record}
	media := &countingCleanupMedia{}
	writes := &cleanupWrites{}
	r.deps.CleanupSessions = &cleanupPage{session: session}
	r.deps.CleanupTerminals = writes
	r.deps.Media = media
	r.build()
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if media.calls != 1 || len(writes.ids) != 0 || r.sup.Health().CleanupPending != 1 {
		t.Fatal("unknown became success or retry spun")
	}
	r.clock.advance(time.Minute)
	media.observation.Cleanup = &MediaCleanupObservation{Status: "done", Attempts: 1, Refs: map[string]string{"egress": "absent", "platform_live": "not_published"}}
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(writes.ids) != 1 || r.sup.Health().CleanupPending != 0 {
		t.Fatal("recovery lost")
	}
}

// A first cleanup-mirror failure (startup race) is not stuck; a repeated one still is.
func TestCleanupMirrorStuckOnlyAfterRepeatedFailure(t *testing.T) {
	r := newSupRig(t)
	session := r.sessions.sessions[supStream]
	session.Status = domain.AIRuntimeSessionStatusStopped
	record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: r.id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
	r.terminals.records[tkey(supTenant, supStream, supGen)] = &domain.StoredTerminal{TerminalRecord: record}
	media := &countingCleanupMedia{} // Cleanup == nil: unknown on every read
	r.deps.CleanupSessions = &cleanupPage{session: session}
	r.deps.CleanupTerminals = &cleanupWrites{}
	r.deps.Media = media
	r.build()
	stuck := func() bool {
		r.sup.stuckMu.Lock()
		defer r.sup.stuckMu.Unlock()
		_, ok := r.sup.stuckLast[session.ID]
		return ok
	}
	for i := 1; i <= cleanupStuckAfterAttempts; i++ {
		for range 2 { // the fake pager returns the row, then an empty page that resets its cursor
			if err := r.sup.scanCleanup(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := stuck(), i >= cleanupStuckAfterAttempts; got != want {
			t.Fatalf("attempt %d: stuck=%v want %v", i, got, want)
		}
		if r.sup.Health().CleanupPending != 1 {
			t.Fatalf("attempt %d: pending gauge lost", i)
		}
		r.clock.advance(10 * time.Minute)
	}
}

type absentCleanupMedia struct{ calls int }

func (m *absentCleanupMedia) MediaHealth(context.Context, executioncontract.Identity) (MediaHealth, error) {
	m.calls++
	return MediaHealth{}, fmt.Errorf("%w: %w: media health absent", ErrMediaHealthAbsent, domain.ErrAIRuntimeUnavailable)
}

// A session that never joined media (stream-service answers 404) and whose cleanup already ended has nothing left to mirror:
// the retry must stop instead of staying "stuck" forever. An unfinished cleanup keeps the cautious unknown/backoff behavior.
func TestCleanupMirrorStopsWhenMediaIsAbsentAndCleanupAlreadyEnded(t *testing.T) {
	for _, tc := range []struct {
		status      executioncontract.CleanupStatus
		wantPending int64
	}{
		{executioncontract.CleanupSucceeded, 0},
		{executioncontract.CleanupFailed, 0},
		{executioncontract.CleanupPending, 1},
		{executioncontract.CleanupRetrying, 1},
	} {
		r := newSupRig(t)
		session := r.sessions.sessions[supStream]
		session.Status = domain.AIRuntimeSessionStatusFailed
		record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: r.id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
		record.Cleanup.Status = tc.status
		r.terminals.records[tkey(supTenant, supStream, supGen)] = &domain.StoredTerminal{TerminalRecord: record}
		media := &absentCleanupMedia{}
		writes := &cleanupWrites{}
		r.deps.CleanupSessions = &cleanupPage{session: session}
		r.deps.CleanupTerminals = writes
		r.deps.Media = media
		r.build()
		if err := r.sup.scanCleanup(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := r.sup.Health().CleanupPending; got != tc.wantPending || len(writes.ids) != 0 {
			t.Fatalf("cleanup %s: pending=%d (want %d) writes=%d", tc.status, got, tc.wantPending, len(writes.ids))
		}
	}
}

func (p *cleanupPage) ListCleanupRuntimeSessionsAfter(_ context.Context, after string, _ int) ([]*domain.AIRuntimeSession, error) {
	p.calls++
	if after != "" {
		return nil, nil
	}
	return []*domain.AIRuntimeSession{p.session}, nil
}

type cleanupWrites struct {
	ids    []executioncontract.Identity
	values []executioncontract.Cleanup
}

func (w *cleanupWrites) MergeTerminalCleanup(_ context.Context, id executioncontract.Identity, c executioncontract.Cleanup) (bool, error) {
	w.ids = append(w.ids, id)
	w.values = append(w.values, c)
	return true, nil
}

func TestCleanupMirrorSurvivesRetirementAndRestart(t *testing.T) {
	r := newSupRig(t)
	session := r.sessions.sessions[supStream]
	session.Status = domain.AIRuntimeSessionStatusFailed
	record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: r.id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
	r.terminals.records[tkey(supTenant, supStream, supGen)] = &domain.StoredTerminal{TerminalRecord: record}
	pager := &cleanupPage{session: session}
	writes := &cleanupWrites{}
	r.deps.CleanupSessions = pager
	r.deps.CleanupTerminals = writes
	r.deps.Media = &supMedia{h: MediaHealth{Cleanup: &MediaCleanupObservation{Status: "done", Attempts: 2, Refs: map[string]string{"egress": "stopped", "platform_live": "ended", "media": "delegated"}}}}
	r.build()
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pager.calls != 1 || len(writes.ids) != 1 || writes.ids[0] != r.id || writes.values[0].Status != executioncontract.CleanupSucceeded || writes.values[0].Refs.Media != nil {
		t.Fatalf("retired cleanup lost: %+v", writes)
	}
	r.build()
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(writes.ids) != 2 || r.terminals.recordCall != 0 || r.fence.ends != 0 {
		t.Fatal("restart must mirror existing terminal only")
	}
}

func TestPartialCleanupDoesNotFreezeProgressPlaceholders(t *testing.T) {
	c, final, valid := terminalMediaCleanup(MediaCleanupObservation{Status: "pending", Attempts: 1, LastErrorClass: "cleanup_retry", Refs: map[string]string{"egress": "stopped", "platform_live": "error", "media": "delegated", "livekit_room": "delegated"}})
	if !valid || final || c.Status != executioncontract.CleanupRetrying || c.Refs.Egress == nil || c.Refs.PlatformLive != nil || c.Refs.Media != nil || c.Refs.LiveKitRoom != nil {
		t.Fatalf("provisional refs frozen: %+v", c)
	}
	for _, bad := range []MediaCleanupObservation{{Status: "done"}, {Status: "unknown"}, {Status: "pending", Attempts: -1}, {Status: "pending", Attempts: 1000001}, {Status: "pending", LastErrorClass: "provider-secret"}} {
		if _, _, valid := terminalMediaCleanup(bad); valid {
			t.Fatalf("unknown accepted: %+v", bad)
		}
	}
}

// Paging must advance only past scheduled work when a batch deadline expires.
type cleanupRows struct {
	rows  []*domain.AIRuntimeSession
	after []string
}

func (p *cleanupRows) ListCleanupRuntimeSessionsAfter(_ context.Context, after string, _ int) ([]*domain.AIRuntimeSession, error) {
	p.after = append(p.after, after)
	var out []*domain.AIRuntimeSession
	for _, row := range p.rows {
		if row.ID > after {
			out = append(out, row)
		}
	}
	return out, nil
}
func TestCleanupBatchDeadlineResumesUnscheduledRows(t *testing.T) {
	r := newSupRig(t)
	r.cfg.Concurrency = 1
	r.cfg.ReadTimeout = 30 * time.Millisecond
	pager := &cleanupRows{}
	for _, suffix := range []string{"1", "2", "3"} {
		row := *r.sessions.sessions[supStream]
		row.ID = suffix
		row.RuntimeSessionID = "retired-" + suffix
		row.StreamSessionID = "33333333-3333-3333-3333-33333333333" + suffix
		row.Status = domain.AIRuntimeSessionStatusFailed
		id, err := executionIdentity(&row)
		if err != nil {
			t.Fatal(err)
		}
		record := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: id, Class: executioncontract.FailureRuntimeLost, DetectedAt: r.clock.now()})
		r.terminals.records[tkey(id.TenantID, id.BusinessSessionID, id.Generation)] = &domain.StoredTerminal{TerminalRecord: record}
		pager.rows = append(pager.rows, &row)
	}
	r.deps.CleanupSessions = pager
	r.deps.CleanupTerminals = &cleanupWrites{}
	r.deps.Media = &blockedCleanupMedia{entered: make(chan struct{})}
	r.build()
	started := time.Now()
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) > 300*time.Millisecond || r.sup.cleanupCursor != "1" {
		t.Fatalf("batch unbounded or skipped work: cursor=%s", r.sup.cleanupCursor)
	}
	if err := r.sup.scanCleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(pager.after) != 2 || pager.after[1] != "1" || r.sup.cleanupCursor != "2" {
		t.Fatalf("did not resume unscheduled row: %+v cursor=%s", pager.after, r.sup.cleanupCursor)
	}
}
