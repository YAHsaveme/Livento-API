package consumer

import (
	"context"
	"errors"
	"log/slog"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type LiveChatEventHandler interface {
	HandleChatEvent(ctx context.Context, event eventbus.Event) (*domain.LiveChatInputResult, error)
}

type ChatMessageConsumer struct {
	handler LiveChatEventHandler
	logger  *slog.Logger
}

func NewChatMessageConsumer(handler LiveChatEventHandler, logger *slog.Logger) *ChatMessageConsumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &ChatMessageConsumer{
		handler: handler,
		logger:  logger,
	}
}

func (c *ChatMessageConsumer) Handle(ctx context.Context, event eventbus.Event) error {
	result, err := c.handler.HandleChatEvent(ctx, event)
	if err != nil {
		if errors.Is(err, domain.ErrLiveChatInputSkipped) {
			c.logger.Warn("chat event skipped before AI runtime call",
				"event_id", event.EventID,
				"event_type", event.EventType,
				"reason", reasonFromResult(result),
				"error", err,
			)
			return nil
		}
		c.logger.Error("failed to send chat event to AI runtime",
			"event_id", event.EventID,
			"event_type", event.EventType,
			"error", err,
		)
		return err
	}

	if result == nil {
		c.logger.Debug("chat event handler returned no result", "event_id", event.EventID)
		return nil
	}
	if result.Status == "skipped" {
		c.logger.Info("chat event skipped",
			"event_id", result.EventID,
			"tenant_id", result.TenantID,
			"session_id", result.SessionID,
			"reason", result.Reason,
		)
		return nil
	}

	if domain.IsLiveChatStatusRetryable(result.Status) {
		c.logger.Warn("live chat delivery outcome is unresolved; not acknowledging as delivered",
			"event_id", result.EventID,
			"tenant_id", result.TenantID,
			"session_id", result.SessionID,
			"ai_session_id", result.AISessionID,
			"idempotency_key", result.IdempotencyKey,
			"status", result.Status,
			"reason", result.Reason,
			"attempts", result.Attempts,
		)
		return &domain.LiveChatRetryableError{Status: result.Status, Reason: result.Reason}
	}

	c.logger.Info("chat event sent to AI runtime",
		"event_id", result.EventID,
		"tenant_id", result.TenantID,
		"session_id", result.SessionID,
		"ai_session_id", result.AISessionID,
		"ai_job_id", result.AIJobID,
		"status", result.Status,
	)
	return nil
}

func reasonFromResult(result *domain.LiveChatInputResult) string {
	if result == nil {
		return ""
	}
	return result.Reason
}
