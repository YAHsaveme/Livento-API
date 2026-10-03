package usecase

import (
	"context"
	"log/slog"
	"time"
)

// RunLiveCreditWorker runs intake and settlement passes until ctx ends. A failed pass is logged
// and retried on the next tick: every input is durable, nothing is lost by retrying.
func RunLiveCreditWorker(ctx context.Context, intake *LiveCreditIntake, interval time.Duration, logger *slog.Logger) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		stats, err := intake.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.Error("live credit pass failed", "error", err)
		case stats.Read > 0 || stats.Settled > 0:
			logger.Info("live credit pass", "read", stats.Read, "skipped", stats.Skipped, "settled", stats.Settled, "by_status", stats.ByStatus)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
