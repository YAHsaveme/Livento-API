package usecase

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type TikTokWebhookRecoveryOptions struct {
	PollInterval time.Duration
	BatchSize    int
	MaxAttempts  int
}

func DefaultTikTokWebhookRecoveryOptions() TikTokWebhookRecoveryOptions {
	return TikTokWebhookRecoveryOptions{PollInterval: 2 * time.Second, BatchSize: 8, MaxAttempts: 12}
}

type TikTokWebhookRecovery struct {
	processor webhookProcessor
	options   TikTokWebhookRecoveryOptions
	running   atomic.Bool
	healthy   atomic.Bool
}

func NewTikTokWebhookRecovery(repo domain.PlatformRepository, logger *slog.Logger, options TikTokWebhookRecoveryOptions, clock Clock) (*TikTokWebhookRecovery, error) {
	if repo == nil {
		return nil, errors.New("TikTok webhook repository is required")
	}
	if options.PollInterval < 100*time.Millisecond || options.PollInterval > time.Minute || options.BatchSize < 1 || options.BatchSize > 50 || options.MaxAttempts < 1 || options.MaxAttempts > 100 {
		return nil, errors.New("invalid TikTok webhook recovery bounds")
	}
	return &TikTokWebhookRecovery{processor: newWebhookProcessor(repo, nil, nil, clock, logger), options: options}, nil
}

func (w *TikTokWebhookRecovery) Ready() bool { return w.running.Load() && w.healthy.Load() }

func (w *TikTokWebhookRecovery) Run(ctx context.Context) error {
	if !w.running.CompareAndSwap(false, true) {
		return errors.New("TikTok webhook recovery is already running")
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
				w.processor.logger.Error("TikTok webhook recovery scan failed", "error_kind", "webhook_recovery_database")
			}
			timer.Reset(w.options.PollInterval)
		}
	}
}

func (w *TikTokWebhookRecovery) sweep(ctx context.Context) error {
	for index := 0; index < w.options.BatchSize; index++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := w.processor.clock.Now()
		claimCtx, cancelClaim := context.WithTimeout(ctx, 5*time.Second)
		item, err := w.processor.repo.ClaimNextTikTokWebhook(claimCtx, now, now.Add(webhookProcessingLease), w.options.MaxAttempts)
		cancelClaim()
		if err != nil {
			return err
		}
		if item == nil {
			return nil
		}
		// Owner lookup, action and final state update stay inside the 30s lease.
		actionCtx, cancelAction := context.WithTimeout(ctx, 22*time.Second)
		err = w.processor.completeWebhookClaim(actionCtx, item.Event, item.Claim, func(workCtx context.Context) error {
			if item.Event.Platform != domain.PlatformTikTok {
				return domain.ErrUnsupportedPlatform
			}
			payload := tikTokPayloadFromEvent(item.Event)
			if isTikTokPublicationEvent(item.Event) {
				publication, err := w.processor.resolveTikTokPublicationOwner(workCtx, payload)
				if err != nil {
					return err
				}
				if err := w.processor.repo.BindWebhookEventOwner(workCtx, item.Claim, domain.WebhookEventOwnership{TenantID: publication.TenantID, PlatformConnectionID: publication.ConnectionID}); err != nil {
					return err
				}
			} else if isTikTokOrderEvent(item.Event) {
				order, err := w.processor.resolveTikTokWebhookOrder(workCtx, payload)
				if err != nil {
					return err
				}
				err = w.processor.repo.BindWebhookEventOwner(workCtx, item.Claim, domain.WebhookEventOwnership{TenantID: order.TenantID, PlatformConnectionID: order.ConnectionID})
				if err != nil {
					return err
				}
			}
			return w.processor.applyTikTokWebhook(workCtx, payload)
		})
		cancelAction()
		if err != nil {
			w.processor.logger.Warn("TikTok webhook recovery retained a failed event", "event_id", item.Claim.EventID, "attempt", item.Claim.Attempt, "automatic_retries_exhausted", item.Claim.Attempt >= w.options.MaxAttempts)
		}
	}
	return nil
}
