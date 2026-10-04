package usecase

import (
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// P2-D (round 3): a Stop that CRASHES (never returns) after active->stopping is bounded too.
func TestAStopThatKeepsCrashingIsAbandonedWithoutBeingInvokedAgain(t *testing.T) {
	r := newSupRig(t)
	r.unreachable()
	r.scan()
	r.clock.advance(100 * time.Second)
	r.fence.stopHook = func() error {
		r.sessions.mu.Lock()
		s := r.sessions.sessions[supStream]
		s.Status, s.UpdatedAt = domain.AIRuntimeSessionStatusStopping, r.clock.now()
		r.sessions.mu.Unlock()
		panic("process died inside Stop") // never returns: no failure is ever reported
	}
	for range r.cfg.FenceMaxAttempts + 3 { // N+1 and more crashes
		r.scan()
		r.clock.advance(6 * time.Minute) // the stale stopping row is restored, then Stop is tried again
		r.scan()
		r.clock.advance(time.Minute)
	}
	if r.fence.stops != r.cfg.FenceMaxAttempts {
		t.Fatalf("Stop must be invoked exactly the bound (%d) times, got %d", r.cfg.FenceMaxAttempts, r.fence.stops)
	}
	if len(r.sessions.lost) != 1 || !strings.Contains(r.logs.String(), "outcome=fence_abandoned") {
		t.Fatalf("lost=%v\n%s", r.sessions.lost, r.logs.String())
	}
}

func TestAnOrphanStopThatKeepsCrashingIsAbandonedToo(t *testing.T) {
	r := newSupRig(t)
	r.sessions.binding[supStream] = "ended"
	r.fence.stopHook = func() error {
		r.sessions.mu.Lock()
		s := r.sessions.sessions[supStream]
		s.Status, s.UpdatedAt = domain.AIRuntimeSessionStatusStopping, r.clock.now()
		r.sessions.mu.Unlock()
		panic("process died inside Stop")
	}
	r.scan()
	r.clock.advance(121 * time.Second)
	for range r.cfg.FenceMaxAttempts + 3 {
		r.scan()
		r.clock.advance(6 * time.Minute)
		r.scan()
		r.clock.advance(time.Minute)
	}
	if r.fence.stops != r.cfg.FenceMaxAttempts || len(r.sessions.lost) != 1 {
		t.Fatalf("stops=%d lost=%v", r.fence.stops, r.sessions.lost)
	}
}
