package scheduler

import (
	"context"
	"testing"
	"time"

	streamconfig "github.com/livento/livento/cmd/stream-service/internal/config"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// fakeUsecase: every sweeper blocks until its context ends (a hung LiveKit); the reconciler records
// the state of the context it receives.
type fakeUsecase struct {
	domain.StreamUsecase
	reconcileCtxErr   error
	reconcileDeadline bool
	reconcileRan      bool
}

func hang(ctx context.Context) { <-ctx.Done() }

func (f *fakeUsecase) PrepareDueSessions(ctx context.Context, _ time.Duration, _ int) ([]*domain.StreamSession, error) {
	hang(ctx)
	return nil, nil
}
func (f *fakeUsecase) RequestOverdueStops(ctx context.Context, _ int) ([]*domain.StreamSession, error) {
	hang(ctx)
	return nil, nil
}
func (f *fakeUsecase) FailStalePreparingSessions(ctx context.Context, _ time.Duration, _ int) ([]*domain.StreamSession, error) {
	hang(ctx)
	return nil, nil
}
func (f *fakeUsecase) FailStaleEndingSessions(ctx context.Context, _ time.Duration, _ int) ([]*domain.StreamSession, error) {
	hang(ctx)
	return nil, nil
}
func (f *fakeUsecase) ReconcileTerminalEgress(ctx context.Context, _ int) (int, error) {
	f.reconcileRan = true
	f.reconcileCtxErr = ctx.Err()
	_, f.reconcileDeadline = ctx.Deadline()
	return 0, nil
}

// Review 3 F3: sweepers that consume the whole tick budget (hung LiveKit) must not starve the
// reconciler: it runs last, with its own budget derived from the process context.
func TestReconcilerHasItsOwnBudgetWhenSweepersExhaustTheTick(t *testing.T) {
	uc := &fakeUsecase{}
	runner := NewRunner(uc, streamconfig.StreamConfig{SchedulerEnabled: true, PollInterval: 100 * time.Millisecond, BatchSize: 5}, nil)
	start := time.Now()
	runner.tick(context.Background())
	if !uc.reconcileRan {
		t.Fatal("the reconciler did not run")
	}
	if uc.reconcileCtxErr != nil {
		t.Fatalf("the reconciler started with an expired context: %v (starved by the sweepers)", uc.reconcileCtxErr)
	}
	if !uc.reconcileDeadline {
		t.Fatal("the reconciler has no deadline of its own")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("tick took %s with a 100ms budget", d)
	}
}
