package scheduler

import (
	"context"
	"log/slog"
	"time"

	streamconfig "github.com/livento/livento/cmd/stream-service/internal/config"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type Runner struct {
	usecase domain.StreamUsecase
	cfg     streamconfig.StreamConfig
	logger  *slog.Logger
}

func NewRunner(usecase domain.StreamUsecase, cfg streamconfig.StreamConfig, logger *slog.Logger) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		usecase: usecase,
		cfg:     cfg,
		logger:  logger,
	}
}

func (r *Runner) Run(ctx context.Context) {
	if !r.cfg.SchedulerEnabled {
		r.logger.Info("stream scheduler disabled")
		return
	}
	if r.cfg.PollInterval <= 0 {
		r.cfg.PollInterval = 15 * time.Second
	}
	if r.cfg.BatchSize <= 0 {
		r.cfg.BatchSize = 25
	}

	r.logger.Info("stream scheduler started",
		"poll_interval", r.cfg.PollInterval.String(),
		"preparation_lead", r.cfg.PreparationLead.String(),
		"preparation_timeout", r.cfg.PreparationTimeout.String(),
		"ending_timeout", r.cfg.EndingTimeout.String(),
		"batch_size", r.cfg.BatchSize,
	)

	r.tick(ctx)

	ticker := time.NewTicker(r.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			r.logger.Info("stream scheduler stopped")
			return
		case <-ticker.C:
			r.tick(ctx)
		}
	}
}

func (r *Runner) tick(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, minDuration(r.cfg.PollInterval, 30*time.Second))
	defer cancel()

	prepared, err := r.usecase.PrepareDueSessions(tickCtx, r.cfg.PreparationLead, r.cfg.BatchSize)
	if err != nil {
		r.logger.Error("stream scheduler prepare sweep failed", "error", err)
	} else if len(prepared) > 0 {
		r.logger.Info("stream scheduler prepared sessions", "count", len(prepared))
	}

	stopping, err := r.usecase.RequestOverdueStops(tickCtx, r.cfg.BatchSize)
	if err != nil {
		r.logger.Error("stream scheduler stop sweep failed", "error", err)
	} else if len(stopping) > 0 {
		r.logger.Info("stream scheduler requested session stops", "count", len(stopping))
	}

	stalePreparing, err := r.usecase.FailStalePreparingSessions(tickCtx, r.cfg.PreparationTimeout, r.cfg.BatchSize)
	if err != nil {
		r.logger.Error("stream scheduler preparing timeout sweep failed", "error", err)
	} else if len(stalePreparing) > 0 {
		r.logger.Warn("stream scheduler failed stale preparing sessions", "count", len(stalePreparing))
	}

	staleEnding, err := r.usecase.FailStaleEndingSessions(tickCtx, r.cfg.EndingTimeout, r.cfg.BatchSize)
	if err != nil {
		r.logger.Error("stream scheduler ending timeout sweep failed", "error", err)
	} else if len(staleEnding) > 0 {
		r.logger.Warn("stream scheduler failed stale ending sessions", "count", len(staleEnding))
	}

	// Guarantees "no egress outlives a terminal session" even if an inline stop failed, a client
	// disconnected or the process crashed between the commit and the stop.
	// Its own budget, derived from the process context and not from the sweepers' tickCtx: a hung
	// LiveKit that ate the sweepers' budget must not starve the reconciler (or the other way round).
	reconcileCtx, reconcileCancel := context.WithTimeout(ctx, minDuration(r.cfg.PollInterval, 30*time.Second))
	defer reconcileCancel()
	if n, err := r.usecase.ReconcileTerminalEgress(reconcileCtx, r.cfg.BatchSize); err != nil {
		r.logger.Error("stream scheduler egress reconcile failed", "error", err)
	} else if n > 0 {
		r.logger.Info("stream scheduler stopped leftover egress of terminal sessions", "sessions", n)
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 {
		return b
	}
	if a < b {
		return a
	}
	return b
}
