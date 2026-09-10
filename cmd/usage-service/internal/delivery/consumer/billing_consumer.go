package consumer

import (
	"context"
	"errors"
	"log/slog"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type UsageEventHandler interface {
	HandleUsageEvent(ctx context.Context, event eventbus.Event) (*domain.RecordUsageResult, error)
}

type BillingConsumer struct {
	handler UsageEventHandler
	logger  *slog.Logger
}

func NewBillingConsumer(handler UsageEventHandler, logger *slog.Logger) *BillingConsumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &BillingConsumer{
		handler: handler,
		logger:  logger,
	}
}

func (c *BillingConsumer) Handle(ctx context.Context, event eventbus.Event) error {
	result, err := c.handler.HandleUsageEvent(ctx, event)
	if err != nil {
		if errors.Is(err, domain.ErrUsageEventInvalid) ||
			errors.Is(err, domain.ErrUsageEventSkipped) ||
			errors.Is(err, domain.ErrUsageEventConflict) {
			c.logger.Warn("usage event skipped",
				"event_id", event.EventID,
				"event_type", event.EventType,
				"reason", reasonFromResult(result),
				"error", err,
			)
			return nil
		}
		c.logger.Error("usage event failed",
			"event_id", event.EventID,
			"event_type", event.EventType,
			"error", err,
		)
		return err
	}

	if result == nil {
		c.logger.Debug("usage event handler returned no result", "event_id", event.EventID)
		return nil
	}
	if result.Skipped {
		c.logger.Info("usage event skipped",
			"event_id", event.EventID,
			"event_type", event.EventType,
			"reason", result.SkipReason,
		)
		return nil
	}

	c.logger.Info("usage event handled",
		"event_id", event.EventID,
		"tenant_id", result.TenantID,
		"source_event_id", result.SourceEventID,
		"status", result.Status,
		"entries_inserted", result.EntriesInserted,
	)
	return nil
}

func reasonFromResult(result *domain.RecordUsageResult) string {
	if result == nil {
		return ""
	}
	return result.SkipReason
}
