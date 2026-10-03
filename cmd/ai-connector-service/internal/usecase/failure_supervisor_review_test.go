package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// Review round 1 (Codex): one test per finding, each failing without its fix.

func http503() error { return &AIRuntimeHTTPError{StatusCode: 503, Detail: "deploying"} }

// P1-3: unknown observations never confirm and never extend the age of an old fault.
func TestUnknownReadsNeverConfirmAFault(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan() // one conclusive failure
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return executioncontract.State{}, http503()
	}
	r.exec.mu.Unlock()
	for range 20 { // 200 s of 503 during a deployment
		r.clock.advance(10 * time.Second)
		r.scan()
	}
	if r.record() != nil || r.notifier.n() != 0 {
		t.Fatal("a connection failure followed by 503s must never mature into runtime_lost")
	}
	// the real failure keeps confirming
	r.unreachable()
	r.clock.advance(10 * time.Second)
	r.scan()
	r.clock.advance(100 * time.Second)
	r.scan()
	if r.record() == nil {
		t.Fatal("a real, conclusive failure must still be decided")
	}
}

func TestAnOldFaultDoesNotMatureThroughALongUnknownStretch(t *testing.T) {
	r := newSupRig(t)
	bad := false
	r.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Selling)
		s.Healthy = &bad
		return s
	})
	r.scan() // unhealthy, conclusive
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return executioncontract.State{}, http503()
	}
	r.exec.mu.Unlock()
	r.clock.advance(10 * time.Minute)
	r.scan() // unknown for ten minutes: nothing is confirmed
	r.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Selling)
		s.Healthy = &bad
		return s
	})
	r.scan() // the first conclusive observation after the stretch must start over, not decide
	if r.record() != nil {
		t.Fatal("an unhealthy observation from ten minutes ago must not mature on a fresh read")
	}
	r.clock.advance(125 * time.Second)
	r.scan()
	if r.record() == nil {
		t.Fatal("two fresh conclusive observations spanning the grace must decide")
	}
}

// P1-4: the real execution read fails the stream the moment the Runtime reports failed.
func realisticFailedReader(r *supRig) {
	r.exec.mu.Lock()
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		r.sessions.mu.Lock()
		r.sessions.binding[supStream] = "failed" // what the existing failed callback does
		r.sessions.mu.Unlock()
		_ = r.notifier.MarkRuntimeFailed(context.Background(), StreamRuntimeFailedNotification{TenantID: supTenant, StreamSessionID: supStream, Reason: "execution_failed", Generation: supGen})
		return healthyState(executioncontract.Failed), nil
	}
	r.exec.mu.Unlock()
}

func TestOrphanHandlingWritesTheRequiredTerminalRecordBeforeStopping(t *testing.T) {
	r := newSupRig(t)
	realisticFailedReader(r)
	var recordsAtStop = -1
	r.fence.onStop = func() { recordsAtStop = r.terminals.count() }
	r.scan() // the Runtime reports failed; the stream is failed at once
	for range 11 {
		r.clock.advance(10 * time.Second)
		r.scan()
	}
	if r.fence.stops != 0 {
		t.Fatalf("the Runtime must not be stopped before the durable record exists (stops=%d)", r.fence.stops)
	}
	r.clock.advance(20 * time.Second) // past the bounded wait
	r.scan()
	r.scan()
	rec := r.record()
	if rec == nil || rec.Source != executioncontract.SourceAPISupervisor || *rec.FailureClass != executioncontract.FailureRuntimeError {
		t.Fatalf("the supervisor must write its own record after the wait: %+v", rec)
	}
	if recordsAtStop != 1 || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatalf("stop must come after the record: recordsAtStop=%d status=%s", recordsAtStop, r.sessions.status(supStream))
	}
}

func TestOrphanHandlingStopsWithoutASecondRecordWhenTheRuntimeDeliveredItsOwn(t *testing.T) {
	r := newSupRig(t)
	realisticFailedReader(r)
	r.scan()
	class := executioncontract.FailureControlLost
	rt := executioncontract.TerminalRecord{Identity: r.id, TerminalPhase: executioncontract.Failed, ReasonCode: executioncontract.ReasonExecutionFailed,
		FailureClass: &class, BusinessOutcome: executioncontract.OutcomeFailed, Source: executioncontract.SourceRuntime,
		TerminalAt: r.clock.now(), RecordedAt: r.clock.now(), Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := r.terminals.RecordTerminal(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(time.Second)
	r.scan() // the orphan window opens
	r.clock.advance(125 * time.Second)
	r.scan()
	if r.terminals.count() != 1 || r.record().Source != executioncontract.SourceRuntime || r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped {
		t.Fatalf("records=%d status=%s", r.terminals.count(), r.sessions.status(supStream))
	}
}

// P1-5: a crash inside Stop leaves the row stopping; it must be resumed, retried and bounded.
func TestAnInterruptedStopIsResumedAndEventuallyBounded(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	r.clock.advance(100 * time.Second)
	crashed := 0
	r.fence.stopHook = func() error { // Stop persisted `stopping`, then the process died
		crashed++
		r.sessions.mu.Lock()
		s := r.sessions.sessions[supStream]
		s.Status, s.UpdatedAt = domain.AIRuntimeSessionStatusStopping, r.clock.now()
		r.sessions.mu.Unlock()
		return errors.New("process died")
	}
	r.scan() // decision, record, notify, then the fence crashes inside Stop
	if r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopping {
		t.Fatalf("setup: %s", r.sessions.status(supStream))
	}
	r.scan() // not stale yet: left alone
	if r.sup.Health().StoppingResumed != 0 {
		t.Fatal("a recent stopping row belongs to a live Stop")
	}
	r.clock.advance(6 * time.Minute)
	r.fence.stopHook = nil // the restarted process
	r.scan()               // the stale stopping row is put back to active
	if r.sup.Health().StoppingResumed != 1 {
		t.Fatalf("the interrupted stop must be resumed: %+v", r.sup.Health())
	}
	r.clock.advance(time.Minute)
	r.scan() // the decision's fence step runs again and now succeeds
	if r.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped || r.terminals.count() != 1 {
		t.Fatalf("status=%s records=%d", r.sessions.status(supStream), r.terminals.count())
	}
	// a Stop that keeps crashing is bounded: abandoned with an ERROR, never retried forever
	b := newSupRig(t)
	b.unreachable()
	b.scan()
	b.clock.advance(100 * time.Second)
	b.fence.stopHook = func() error {
		b.sessions.mu.Lock()
		s := b.sessions.sessions[supStream]
		s.Status, s.UpdatedAt = domain.AIRuntimeSessionStatusStopping, b.clock.now()
		b.sessions.mu.Unlock()
		return errors.New("process died")
	}
	for range 12 {
		b.scan()
		b.clock.advance(6 * time.Minute)
		b.scan()
		b.clock.advance(time.Minute)
	}
	if len(b.sessions.lost) != 1 || !strings.Contains(b.logs.String(), "outcome=fence_abandoned") {
		t.Fatalf("lost=%v\n%s", b.sessions.lost, b.logs.String())
	}
}

// P1-6: unknown is never failed; the Live-gone detector needs two definitive readings apart.
func TestStalePlatformObservationIsOnlyAWarningNeverAFailure(t *testing.T) {
	since := time.Now().Add(-time.Hour)
	m := &supMedia{h: MediaHealth{PlatformUnknownSince: &since}}
	r := mediaRig(t, m)
	for range 30 {
		r.scan()
		r.clock.advance(time.Minute)
	}
	if r.record() != nil || r.notifier.n() != 0 {
		t.Fatal("a provider read outage must never kill a healthy broadcast")
	}
	if r.sup.Health().FaultsOpen["platform_unknown"] != 1 {
		t.Fatalf("the unknown platform must be visible as a gauge: %+v", r.sup.Health().FaultsOpen)
	}
}

func TestLiveGoneNeedsTwoDefinitiveReadingsSeparatedByTheRecheckGap(t *testing.T) {
	gone := MediaHealth{Unusable: []MediaUnusable{{Source: "platform", Reason: mediaReasonLiveEndedExternally, Since: time.Now()}}}
	m := &supMedia{h: gone}
	r := newSupRig(t)
	m.clock = r.clock
	r.cfg.LiveGoneGrace, r.cfg.LiveGoneRecheckGap = 5*time.Second, 20*time.Second
	r.deps.Media = m
	r.build()
	r.scan()
	r.clock.advance(6 * time.Second) // grace elapsed, recheck gap not
	r.scan()
	if r.record() != nil {
		t.Fatal("two readings inside the recheck gap must not decide")
	}
	// one definitive reading, then the platform becomes unreadable: unknown must not be the second reading
	m.err = errors.New("stream-service down")
	r.clock.advance(time.Hour)
	r.scan()
	if r.record() != nil {
		t.Fatal("an unreadable read must not satisfy the second reading")
	}
	m.err = nil
	r.clock.advance(time.Second)
	r.scan() // first conclusive reading after a long unknown stretch restarts the window
	if r.record() != nil {
		t.Fatal("the window restarts after an unknown stretch")
	}
	r.clock.advance(21 * time.Second)
	r.scan()
	rec := r.record()
	if rec == nil || *rec.FailureClass != executioncontract.FailurePlatformFailed {
		t.Fatalf("two definitive readings apart must decide: %+v", rec)
	}
}

// P2-7: the starting row is retired only after the stream was notified.
func TestStartingRowStaysUntilTheStreamWasNotifiedAndRetriesBounded(t *testing.T) {
	r := newSupRig(t)
	const stream = "33333333-3333-3333-3333-333333333333"
	r.sessions.add(&domain.AIRuntimeSession{ID: "00000000-0000-0000-0000-000000000002", TenantID: supTenant, StreamSessionID: stream,
		Status: domain.AIRuntimeSessionStatusStarting, UpdatedAt: r.clock.now().Add(-20 * time.Minute), Metadata: map[string]any{"execution_generation": "g9"}})
	r.notifier.err = errors.New("stream-service down")
	r.scan()
	if r.sessions.status(stream) != domain.AIRuntimeSessionStatusStarting {
		t.Fatal("the row must not be retired before the notification succeeded")
	}
	n := r.notifier.n()
	r.scan() // inside the backoff
	if r.notifier.n() != n {
		t.Fatal("a failing callback must back off")
	}
	// the process restarts: the row is still listed, so the notification is not lost
	r.build()
	r.notifier.err = nil
	r.clock.advance(time.Minute)
	r.scan()
	if r.sessions.status(stream) != domain.AIRuntimeSessionStatusFailed || r.sup.Health().StartingFailed != 1 {
		t.Fatalf("status=%s health=%+v", r.sessions.status(stream), r.sup.Health())
	}
	// stuck is loud
	s := newSupRig(t)
	s.sessions.add(&domain.AIRuntimeSession{ID: "00000000-0000-0000-0000-000000000009", TenantID: supTenant, StreamSessionID: "44444444-4444-4444-4444-444444444444",
		Status: domain.AIRuntimeSessionStatusStarting, UpdatedAt: s.clock.now().Add(-20 * time.Minute), Metadata: map[string]any{}})
	s.notifier.err = errors.New("down")
	for range 8 {
		s.scan()
		s.clock.advance(2 * time.Minute)
	}
	if !strings.Contains(s.logs.String(), "outcome=stuck") || s.sup.Health().StuckSessions != 1 {
		t.Fatalf("a stuck start notification must be an ERROR and a counter:\n%s", s.logs.String())
	}
}

// P1-1 (a): the lease recovery never re-arms a decided or terminal execution.
func TestLeaseRecoverySkipsEverySupervisorDecidedExecution(t *testing.T) {
	rt, pager := fleet(3, executioncontract.Selling, true)
	for i, s := range pager.list {
		gen := s.Metadata["execution_generation"].(string)
		switch i {
		case 0: // a supervisor decision of ANY class
			s.Metadata[supervisorMetaKey] = map[string]any{"generation": gen, "decision": map[string]any{"class": "runtime_error"}}
		case 1: // API-held terminal evidence
			s.Metadata[executioncontract.MetaTerminalPhase] = "failed"
			s.Metadata[executioncontract.MetaTerminalGeneration] = gen
		}
	}
	loop := quietLoop(t, rt, newFakeUsage(&fakeClock{t: time.Now()}, 1<<40), LiveCreditLeaseConfig{})
	loop.SetSupervisorAware(true)
	if err := loop.Recover(context.Background(), pager); err != nil {
		t.Fatal(err)
	}
	loop.mu.Lock()
	defer loop.mu.Unlock()
	if len(loop.runs) != 1 || loop.runs["b00002"] == nil {
		t.Fatalf("only the undecided session may be re-armed: %v", loop.runs)
	}
}

// A fault that already spans its grace is still not confirmed by a scan that did not conclude it.
func TestConfirmationRequiresACurrentConclusiveObservation(t *testing.T) {
	r := newSupRig(t)
	now := r.clock.now()
	st := supervisorState{Generation: supGen, Faults: map[string]faultObs{
		detUnhealthy.key: {First: now.Add(-10 * time.Minute), Last: now.Add(-time.Minute), N: 9},
	}, cfg: r.cfg, fresh: map[string]bool{}}
	if _, ok := r.sup.confirmed(st, now); ok {
		t.Fatal("an unknown scan must never confirm a historical fault")
	}
	st.fresh[detUnhealthy.key] = true
	if class, ok := r.sup.confirmed(st, now); !ok || class != executioncontract.FailureRuntimeError {
		t.Fatalf("a current conclusive observation confirms: %v %v", class, ok)
	}
}

// Strict inertness: without the supervisor flag the recovery arms exactly as before.
func TestLeaseRecoveryIgnoresSupervisorEvidenceWhenTheFlagIsOff(t *testing.T) {
	rt, pager := fleet(2, executioncontract.Selling, true)
	gen := pager.list[0].Metadata["execution_generation"].(string)
	pager.list[0].Metadata[executioncontract.MetaTerminalPhase] = "failed"
	pager.list[0].Metadata[executioncontract.MetaTerminalGeneration] = gen
	loop := quietLoop(t, rt, newFakeUsage(&fakeClock{t: time.Now()}, 1<<40), LiveCreditLeaseConfig{})
	if err := loop.Recover(context.Background(), pager); err != nil {
		t.Fatal(err)
	}
	loop.mu.Lock()
	defer loop.mu.Unlock()
	if len(loop.runs) != 2 {
		t.Fatalf("flag off: nothing may be skipped, got %d armed", len(loop.runs))
	}
}
