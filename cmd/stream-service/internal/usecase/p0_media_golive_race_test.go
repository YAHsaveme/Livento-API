package usecase

import (
	"context"
	"sync"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// blockingGate is a DOUBLE: PrepareGoLive parks until released, so a second GoLive can arrive meanwhile.
type blockingGate struct {
	mu               sync.Mutex
	prepared, faults int
	entered, release chan struct{}
	onPrepare        func()
}

func (g *blockingGate) Applies(context.Context, string, string) (bool, error) { return true, nil }
func (g *blockingGate) PrepareGoLive(context.Context, string, string) error {
	g.mu.Lock()
	g.prepared++
	first := g.prepared == 1
	g.mu.Unlock()
	if first && g.entered != nil {
		close(g.entered)
		<-g.release
	}
	if g.onPrepare != nil {
		g.onPrepare()
	}
	return nil
}
func (g *blockingGate) MediaLive(context.Context, string, string, string) bool { return true }
func (g *blockingGate) FaultCleanup(context.Context, string, string, string) {
	g.mu.Lock()
	g.faults++
	g.mu.Unlock()
}

// F2: a duplicate concurrent GoLive is serialized; the loser sees LIVE and returns it with no publish and no cleanup.
func TestConcurrentGoLiveLoserReturnsLiveWithoutSideEffects(t *testing.T) {
	gate := &blockingGate{entered: make(chan struct{}), release: make(chan struct{})}
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(true), gate)
	ctx := context.Background()
	if _, err := uc.MarkReady(ctx, s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	call := func() {
		got, err := uc.GoLive(ctx, s.TenantID, s.ID, "owner-1", domain.TransitionRequest{})
		if err == nil && got.Status != domain.StatusLive {
			t.Errorf("status = %s", got.Status)
		}
		results <- err
	}
	go call()
	<-gate.entered // A is inside PrepareGoLive
	go call()      // B arrives while A publishes
	close(gate.release)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatalf("GoLive %d: %v", i, err)
		}
	}
	if gate.prepared != 1 || gate.faults != 0 {
		t.Fatalf("prepared=%d faults=%d, want 1 and 0", gate.prepared, gate.faults)
	}
}

// F2 defense in depth (multi-replica without the DB lock, ctx errors after commit): when the
// READY -> LIVE transition fails but a fresh read shows LIVE, GoLive is a success and never cleans up.
func TestGoLiveTransitionFailureOnAlreadyLiveSessionIsIdempotentAndDoesNotCleanUp(t *testing.T) {
	gate := &blockingGate{}
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(true), gate)
	ctx := context.Background()
	if _, err := uc.MarkReady(ctx, s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	gate.onPrepare = func() { // the other replica wins the transition while this one publishes
		if _, err := uc.(*streamUsecase).readinessTransition(ctx, s.TenantID, s.ID, domain.StatusLive, "owner-1", "live_started",
			domain.EventSessionStarted, domain.StatusPatch{}, goLiveCheck("", true)); err != nil {
			t.Errorf("other replica: %v", err)
		}
	}
	got, err := uc.GoLive(ctx, s.TenantID, s.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || got == nil || got.Status != domain.StatusLive {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if gate.faults != 0 {
		t.Fatalf("FaultCleanup ran %d time(s) against a LIVE session", gate.faults)
	}
}
