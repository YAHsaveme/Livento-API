package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type EventBusPublisher interface {
	Publish(ctx context.Context, topic string, event eventbus.Event) error
}

type KafkaSessionEventPublisher struct {
	publisher EventBusPublisher
	logger    *slog.Logger
}

func NewKafkaSessionEventPublisher(publisher EventBusPublisher, logger *slog.Logger) KafkaSessionEventPublisher {
	if logger == nil {
		logger = slog.Default()
	}
	return KafkaSessionEventPublisher{
		publisher: publisher,
		logger:    logger,
	}
}

func (p KafkaSessionEventPublisher) PublishSessionEvent(ctx context.Context, event domain.StreamLifecycleEvent) error {
	if p.publisher == nil {
		return nil
	}
	occurredAt := event.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}

	busEvent := eventbus.Event{
		EventID:       uuid.NewString(),
		EventType:     event.EventType,
		EventVersion:  event.EventVersion,
		TenantID:      event.TenantID,
		SessionID:     event.SessionID,
		CorrelationID: event.CorrelationID,
		OccurredAt:    occurredAt,
		Payload:       event.Payload,
	}
	if busEvent.EventVersion == "" {
		busEvent.EventVersion = "1.0"
	}

	if err := p.publisher.Publish(ctx, event.EventType, busEvent); err != nil {
		p.logger.Error("failed to publish stream event to event bus",
			"event_type", event.EventType,
			"tenant_id", event.TenantID,
			"session_id", event.SessionID,
			"error", err,
		)
		return err
	}

	p.logger.Info("stream event published to event bus",
		"event_id", busEvent.EventID,
		"event_type", event.EventType,
		"tenant_id", event.TenantID,
		"session_id", event.SessionID,
	)
	return nil
}
