package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// Review round 2 (Codex).

func (r *supRig) state() supervisorState {
	r.sessions.mu.Lock()
	defer r.sessions.mu.Unlock()
	return loadSupervisorState(r.sessions.sessions[supStream].Metadata, supGen)
}

// P1-B: one cached definitive provider answer, read many times, is ONE observation.
func TestACachedProviderAnswerReadRepeatedlyIsNotAGrowingFault(t *testing.T) {
	m := &supMedia{h: MediaHealth{Unusable: []MediaUnusable{{Source: "platform", Reason: mediaReasonLiveEndedExternally}}}}
	r := newSupRig(t)
	m.clock = r.clock
	r.cfg.LiveGoneGrace, r.cfg.LiveGoneRecheckGap, r.cfg.MediaObservationMaxAge = 5*time.Second, 20*time.Second, 55*time.Second
	r.deps.Media = m
	r.build()
	r.scan()        // the monitor observed the Live gone once, at t0 ...
	m.cached = true // ... and later provider timeouts leave the interval open with that same observation time
	for range 5 {
		r.clock.advance(10 * time.Second)
		r.scan()
	}
	if r.record() != nil {
		t.Fatal("re-reading one cached answer must never satisfy the recheck gap")
	}
	if got := r.state().Faults[detLiveGone.key].N; got != 1 {
		t.Fatalf("one provider reading is one observation, got %d", got)
	}
	// beyond the freshness bound the old observation is unknown and still decides nothing
	r.clock.advance(10 * time.Minute)
	r.scan()
	if r.record() != nil {
		t.Fatal("a stale provider observation is unknown")
	}
	// two distinct provider readings far enough apart do decide
	m.cached = false
	r.scan()
	r.clock.advance(21 * time.Second)
	r.scan()
	if r.record() == nil {
		t.Fatal("two distinct definitive readings apart must decide")
	}
}

func TestEveryMediaFaultKindUsesProviderTimeNotReadTime(t *testing.T) {
	for _, u := range []MediaUnusable{{Source: "media", Reason: "egress_not_active"}, {Source: "platform", Reason: "ingest_unhealthy"}} {
		m := &supMedia{h: MediaHealth{Unusable: []MediaUnusable{u}}}
		r := mediaRig(t, m)
		r.scan()
		m.cached = true
		for range 20 { // 200 s of cached reads, longer than any grace
			r.clock.advance(10 * time.Second)
			r.scan()
		}
		if r.record() != nil {
			t.Fatalf("%s: cached reads must not mature a fault", u.Source)
		}
	}
}

// P1-C: two supervisors and a crash inside Stop.
func TestTwoSupervisorsAndACrashInStopNeverFinishTheDecisionEarly(t *testing.T) {
	a := newSupRig(t)
	b, err := NewFailureSupervisor(a.cfg, a.deps)
	if err != nil {
		t.Fatal(err)
	}
	a.unreachable()
	a.scan()
	a.clock.advance(100 * time.Second)
	a.fence.stopHook = func() error { // replica A won active->stopping, then died inside Stop
		a.sessions.mu.Lock()
		s := a.sessions.sessions[supStream]
		s.Status, s.UpdatedAt = domain.AIRuntimeSessionStatusStopping, a.clock.now()
		a.sessions.mu.Unlock()
		panic("replica A died") // a real crash: nothing after this point is persisted
	}
	a.scan()
	if got := a.state().Decision.Attempts[stepFence]; got != 1 {
		t.Fatalf("the attempt must be persisted BEFORE Stop even though it crashed: %d", got)
	}
	// replica B now meets a `stopping` row: someone else is mid-stop, which is NOT done
	a.fence.stopHook = nil
	a.clock.advance(time.Minute)
	if err := b.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := a.state().Decision; d == nil || d.Finished {
		t.Fatalf("B must not mark the decision finished while A is mid-stop: %+v", d)
	}
	if a.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopping {
		t.Fatalf("status = %s", a.sessions.status(supStream))
	}
	// A is dead: the stale stopping row is restored and the decision completes for real
	a.clock.advance(6 * time.Minute)
	if err := b.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.clock.advance(time.Minute)
	if err := b.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.sessions.status(supStream) != domain.AIRuntimeSessionStatusStopped || !a.state().Decision.Finished {
		t.Fatalf("status = %s decision = %+v", a.sessions.status(supStream), a.state().Decision)
	}
}

// P1-D: an orphan whose Runtime cannot be reached is bounded exactly like a decided stop.
func TestAnUnreachableOrphanIsBoundedWithBackoffStuckErrorAndMarkLost(t *testing.T) {
	r := newSupRig(t)
	r.sessions.binding[supStream] = "ended"
	r.fence.stopErr = fmt.Errorf("%w: refused", domain.ErrAIRuntimeUnavailable)
	r.scan() // the orphan window opens
	r.clock.advance(121 * time.Second)
	r.scan() // attempt 1
	stops := r.fence.stops
	r.scan() // inside the backoff: no new attempt
	if r.fence.stops != stops {
		t.Fatal("an orphan stop must back off, not retry on every scan")
	}
	for range 40 {
		r.clock.advance(6 * time.Minute)
		r.scan()
	}
	if r.fence.stops != r.cfg.FenceMaxAttempts {
		t.Fatalf("stops = %d, want exactly the bound %d", r.fence.stops, r.cfg.FenceMaxAttempts)
	}
	if len(r.sessions.lost) != 1 || !strings.Contains(r.logs.String(), "level=ERROR") || !strings.Contains(r.logs.String(), "outcome=fence_abandoned") {
		t.Fatalf("lost=%v\n%s", r.sessions.lost, r.logs.String())
	}
	if r.sup.Health().FenceAbandoned != 1 {
		t.Fatalf("health = %+v", r.sup.Health())
	}
}

func TestAnOrphanBehindAnotherReplicasStopIsWaitedForNotCountedDone(t *testing.T) {
	r := newSupRig(t)
	r.sessions.binding[supStream] = "ended"
	r.sessions.mu.Lock()
	r.sessions.sessions[supStream].Status = domain.AIRuntimeSessionStatusStopping
	r.sessions.mu.Unlock()
	if _, err := r.fence.Stop(context.Background(), supTenant, supStream); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("setup: %v", err)
	}
	done, wait, err := r.sup.stopRuntime(context.Background(), r.id)
	if done || !wait || err != nil {
		t.Fatalf("a stopping row is someone else mid-stop: done=%v wait=%v err=%v", done, wait, err)
	}
	r.sessions.mu.Lock()
	r.sessions.sessions[supStream].Status = domain.AIRuntimeSessionStatusStopped
	r.sessions.mu.Unlock()
	if done, wait, err = r.sup.stopRuntime(context.Background(), r.id); !done || wait || err != nil {
		t.Fatalf("a stopped row is done: %v %v %v", done, wait, err)
	}
}

// cheap fix 1: a healthy session does not write its metadata every scan.
func TestHealthySessionsWriteMetadataAtMostEverySoftInterval(t *testing.T) {
	r := newSupRig(t)
	for range 30 { // 300 s of healthy scans
		r.scan()
		r.clock.advance(10 * time.Second)
	}
	if r.sessions.merges > 2 {
		t.Fatalf("a healthy session wrote its metadata %d times in 5 minutes", r.sessions.merges)
	}
	before := r.sessions.merges
	r.clock.advance(6 * time.Minute)
	r.scan()
	if r.sessions.merges != before+1 {
		t.Fatalf("one refresh after the soft interval: %d -> %d", before, r.sessions.merges)
	}
}

// the decision carries the NEWEST observed sequence even though soft fields are persisted lazily
func TestTheDecisionUsesTheNewestObservedSequence(t *testing.T) {
	r := newSupRig(t)
	seq := uint64(7)
	r.answers(func() executioncontract.State {
		s := healthyState(executioncontract.Selling)
		s.Sequence = seq
		return s
	})
	r.scan()
	for i := 0; i < 5; i++ {
		seq += 10
		r.clock.advance(10 * time.Second)
		r.scan()
	}
	r.unreachable()
	r.scan()
	r.clock.advance(100 * time.Second)
	r.scan()
	rec := r.record()
	if rec == nil || rec.TerminalSequence != seq {
		t.Fatalf("terminal_sequence = %v, want the newest observed %d", rec, seq)
	}
}
