package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/segmentio/kafka-go"
)

type Reader interface {
	FetchMessage(context.Context) (kafka.Message, error)
	CommitMessages(context.Context, ...kafka.Message) error
	Close() error
}

type DeadLetterPublisher interface {
	Publish(context.Context, kafka.Message, error) error
}

type Runner struct {
	reader   Reader
	ingestor domain.EventIngestor
	dlq      DeadLetterPublisher
	logger   *slog.Logger
}

func NewRunner(reader Reader, ingestor domain.EventIngestor, dlq DeadLetterPublisher, logger *slog.Logger) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{reader: reader, ingestor: ingestor, dlq: dlq, logger: logger}
}

func (r *Runner) Run(ctx context.Context) error {
	for {
		message, err := r.reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("fetch analytics event: %w", err)
		}
		var event eventbus.Event
		if err := json.Unmarshal(message.Value, &event); err != nil {
			if r.dlq == nil {
				return fmt.Errorf("decode analytics event at %s/%d/%d: %w", message.Topic, message.Partition, message.Offset, err)
			}
			if dlqErr := r.dlq.Publish(ctx, message, err); dlqErr != nil {
				return fmt.Errorf("publish analytics dead letter: %w", dlqErr)
			}
			if err := r.reader.CommitMessages(ctx, message); err != nil {
				return fmt.Errorf("commit dead-lettered event: %w", err)
			}
			continue
		}
		metadata := domain.KafkaMetadata{Topic: message.Topic, Partition: message.Partition, Offset: message.Offset}
		if err := r.ingestor.Ingest(ctx, event, metadata); err != nil {
			return fmt.Errorf("ingest analytics event %s: %w", event.EventID, err)
		}
		if err := r.reader.CommitMessages(ctx, message); err != nil {
			return fmt.Errorf("commit analytics event %s: %w", event.EventID, err)
		}
		r.logger.Debug("analytics event committed", "event_id", event.EventID, "topic", message.Topic, "offset", message.Offset)
	}
}

type KafkaDeadLetterPublisher struct {
	writer *kafka.Writer
	topic  string
}

func NewKafkaDeadLetterPublisher(cfg config.KafkaConfig, topic string) (*KafkaDeadLetterPublisher, error) {
	transport, err := eventbus.NewKafkaTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &KafkaDeadLetterPublisher{writer: &kafka.Writer{Addr: kafka.TCP(cfg.Brokers...), Transport: transport, Balancer: &kafka.Hash{}, RequiredAcks: kafka.RequireAll}, topic: topic}, nil
}

func (p *KafkaDeadLetterPublisher) Publish(ctx context.Context, source kafka.Message, reason error) error {
	payload, err := json.Marshal(map[string]any{"source_topic": source.Topic, "source_partition": source.Partition, "source_offset": source.Offset, "reason": reason.Error(), "payload": source.Value, "failed_at": time.Now().UTC()})
	if err != nil {
		return err
	}
	return p.writer.WriteMessages(ctx, kafka.Message{Topic: p.topic, Key: source.Key, Value: payload, Time: time.Now().UTC()})
}

func (p *KafkaDeadLetterPublisher) Close() error { return p.writer.Close() }
