package scheduler

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	streamconfig "github.com/livento/livento/cmd/stream-service/internal/config"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// fakeUsecase: every sweeper blocks until its context ends (a hung LiveKit); the reconciler records
// the state of the context it receives.
type fakeUsecase struct {
	domain.StreamUsecase
	reconcileErr      error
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
func (f *fakeUsecase) FailStaleReadySessions(ctx context.Context, _ time.Duration, _ int) ([]*domain.StreamSession, error) {
	hang(ctx)
	return nil, nil
}
func (f *fakeUsecase) FailStaleEndingSessions(ctx context.Context, _ time.Duration, _ int) ([]*domain.StreamSession, error) {
	hang(ctx)
	return nil, nil
}
func (f *fakeUsecase) ReconcileTerminalEgress(ctx context.Context, _ int) (int, error) {
	f.reconcileRan = true
	if f.reconcileErr != nil {
		return 0, f.reconcileErr
	}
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

// A service role without the grants gets ONE error naming the missing grant per 10 minutes, not one
// per tick.
func TestMissingEgressGrantIsNamedAndRateLimited(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	uc := &fakeUsecase{reconcileErr: &pgconn.PgError{Code: "42501", Message: "permission denied for function p0_egress_due_v1"}}
	runner := NewRunner(uc, streamconfig.StreamConfig{SchedulerEnabled: true, PollInterval: 20 * time.Millisecond, BatchSize: 5}, logger)
	for range 3 {
		runner.tick(context.Background())
	}
	out := buf.String()
	if n := strings.Count(out, "lacks EXECUTE on p0_egress_due_v1"); n != 1 {
		t.Fatalf("grant message logged %d times in 3 ticks, want exactly 1:\n%s", n, out)
	}
}

// A sweep that burns its whole budget must not make the next sweep start with an expired context.
type slowFirstUsecase struct {
	fakeUsecase
	stopCtxErr error
}

func (f *slowFirstUsecase) RequestOverdueStops(ctx context.Context, _ int) ([]*domain.StreamSession, error) {
	f.stopCtxErr = ctx.Err()
	return nil, nil
}

func TestSlowSweepDoesNotStarveNextSweep(t *testing.T) {
	uc := &slowFirstUsecase{}
	runner := NewRunner(uc, streamconfig.StreamConfig{SchedulerEnabled: true, PollInterval: 100 * time.Millisecond, BatchSize: 5}, nil)
	runner.tick(context.Background()) // prepare hangs for the full 100ms budget
	if uc.stopCtxErr != nil {
		t.Fatalf("second sweep started with an expired context: %v", uc.stopCtxErr)
	}
}
