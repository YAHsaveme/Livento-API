package eventbus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/pkg/config"
	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
)

type Event struct {
	EventID       string    `json:"event_id"`
	EventType     string    `json:"event_type"`
	EventVersion  string    `json:"event_version"`
	TenantID      string    `json:"tenant_id"`
	SessionID     string    `json:"session_id,omitempty"`
	CorrelationID string    `json:"correlation_id,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
	Payload       any       `json:"payload"`
}

type Producer struct {
	writer             *kafka.Writer
	logger             *slog.Logger
	configurationError error
}

func NewProducer(cfg config.KafkaConfig, logger *slog.Logger) *Producer {
	if logger == nil {
		logger = slog.Default()
	}

	transport, configurationError := NewKafkaTransport(cfg)
	writer := &kafka.Writer{
		Addr:                   kafka.TCP(cfg.Brokers...),
		Transport:              transport,
		AllowAutoTopicCreation: cfg.AllowAutoTopicCreation,
		Balancer:               &kafka.Hash{},
		RequiredAcks:           kafka.RequireAll,
		MaxAttempts:            10,
	}
	return &Producer{
		writer:             writer,
		logger:             logger,
		configurationError: configurationError,
	}
}

func (p *Producer) Publish(ctx context.Context, topic string, event Event) error {
	if p.configurationError != nil {
		return p.configurationError
	}
	b, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}

	msg := kafka.Message{
		Topic: topic,
		Key:   []byte(event.TenantID),
		Value: b,
		Time:  time.Now(),
	}
	otel.GetTextMapPropagator().Inject(ctx, newKafkaHeaderCarrier(&msg.Headers))

	if err := p.writer.WriteMessages(ctx, msg); err != nil {
		return fmt.Errorf("failed to write message: %w", err)
	}

	p.logger.Debug("Event published", "topic", topic, "event_id", event.EventID)
	return nil
}

func (p *Producer) Close() error {
	return p.writer.Close()
}

func NewEvent(eventType, eventVersion, tenantID string, payload any) Event {
	return Event{
		EventID:      uuid.New().String(),
		EventType:    eventType,
		EventVersion: eventVersion,
		TenantID:     tenantID,
		OccurredAt:   time.Now().UTC(),
		Payload:      payload,
	}
}
