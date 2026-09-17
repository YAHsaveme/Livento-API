package usecase

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type tikTokStatusReader interface {
	FetchPostStatus(context.Context, string, string, domain.TikTokPostStatusRequest) (*domain.TikTokPostStatusResponse, error)
}

// Reconciliation only queries known receipts. It never initiates or repeats a post.
type TikTokPublicationReconciler struct {
	repo    domain.TikTokPublicationReconciliationRepository
	reader  tikTokStatusReader
	logger  *slog.Logger
	running atomic.Bool
	healthy atomic.Bool
}

func NewTikTokPublicationReconciler(repo domain.TikTokPublicationReconciliationRepository, reader tikTokStatusReader, logger *slog.Logger) *TikTokPublicationReconciler {
	if logger == nil {
		logger = slog.Default()
	}
	return &TikTokPublicationReconciler{repo: repo, reader: reader, logger: logger}
}
func (w *TikTokPublicationReconciler) Ready() bool { return w.running.Load() && w.healthy.Load() }
func (w *TikTokPublicationReconciler) Run(ctx context.Context) error {
	if !w.running.CompareAndSwap(false, true) {
		return errors.New("TikTok publication reconciler already running")
	}
	defer w.running.Store(false)
	defer w.healthy.Store(false)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			err := w.sweep(ctx)
			w.healthy.Store(err == nil)
			if err != nil && ctx.Err() == nil {
				w.logger.Error("TikTok publication reconciliation unavailable", "error_kind", "publication_reconciliation_database")
			}
			timer.Reset(3 * time.Second)
		}
	}
}
func reconciliationDelay(attempt int) time.Duration {
	// 30s, 1m, 2m, 4m ... 1h; capped within the local 72h recovery window.
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 8 {
		return time.Hour
	}
	delay := 30 * time.Second * time.Duration(1<<uint(attempt-1))
	if delay > time.Hour {
		return time.Hour
	}
	return delay
}
func (w *TikTokPublicationReconciler) sweep(ctx context.Context) error {
	for range 8 {
		claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		item, err := w.repo.ClaimTikTokPublicationCheck(claimCtx)
		cancel()
		if err != nil {
			return err
		}
		if item == nil {
			return nil
		}
		// Includes token refresh and status fetch; shorter than the 2m database lease.
		checkCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
		_, checkErr := w.reader.FetchPostStatus(checkCtx, item.TenantID, item.ConnectionID, domain.TikTokPostStatusRequest{PublishID: item.PublishID})
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := reconciliationDelay(item.Attempt)
		if errors.Is(checkErr, domain.ErrTikTokDisplayRateLimited) {
			delay = time.Minute
		}
		finishCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = w.repo.FinishTikTokPublicationCheck(finishCtx, *item, delay)
		cancel()
		if err != nil {
			return err
		}
		if checkErr != nil {
			w.logger.Warn("TikTok publication status check deferred", "publication_id", item.ID, "attempt", item.Attempt)
		}
	}
	return nil
}
