package eventbus

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/livento/livento/pkg/config"
	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

const (
	deadLetterEventType     = "eventbus.message.dead_lettered"
	deadLetterEventVersion  = "1.0"
	maxDeadLetterRawBytes   = 256 * 1024
	defaultConsumerAttempts = 8
)

type MessageHandler func(ctx context.Context, event Event) error

type ConsumerOption func(*kafka.ReaderConfig)

// WithStartAtLatest makes a new consumer group start at the newest offset.
// Existing consumer groups continue from their committed offset.
func WithStartAtLatest() ConsumerOption {
	return func(cfg *kafka.ReaderConfig) {
		cfg.StartOffset = kafka.LastOffset
	}
}

// WithPartitionWatch makes the group re-check its topic's partitions every 5s and rebalance when
// they change. Without it a group that joined before its topic existed keeps zero partitions
// forever while still reporting healthy. Opt-in, for single-topic groups: with a missing topic
// and broker auto-creation off, kafka-go would rejoin repeatedly, which hurts groups shared by
// several consumers.
func WithPartitionWatch() ConsumerOption {
	return func(cfg *kafka.ReaderConfig) {
		cfg.WatchPartitionChanges = true
		cfg.PartitionWatchInterval = 5 * time.Second
	}
}

type messageReader interface {
	FetchMessage(context.Context) (kafka.Message, error)
	CommitMessages(context.Context, ...kafka.Message) error
	Config() kafka.ReaderConfig
	Close() error
}

type deadLetterPublisher interface {
	Publish(context.Context, string, Event) error
	Close() error
}

// DeadLetterRecord preserves source coordinates and payload material for replay.
// Error text is intentionally omitted because provider errors can contain
// credentials or signed URLs.
type DeadLetterRecord struct {
	SourceTopic       string    `json:"source_topic"`
	SourcePartition   int       `json:"source_partition"`
	SourceOffset      int64     `json:"source_offset"`
	SourceEventID     string    `json:"source_event_id,omitempty"`
	FailureStage      string    `json:"failure_stage"`
	FailureType       string    `json:"failure_type"`
	Attempts          int       `json:"attempts"`
	RawValueBase64    string    `json:"raw_value_base64"`
	RawValueSHA256    string    `json:"raw_value_sha256"`
	RawValueTruncated bool      `json:"raw_value_truncated"`
	FailedAt          time.Time `json:"failed_at"`
}

type Consumer struct {
	reader         messageReader
	topic          string
	logger         *slog.Logger
	handler        MessageHandler
	deadLetter     deadLetterPublisher
	dlqTopic       string
	maxAttempts    int
	initialBackoff time.Duration
	maxBackoff     time.Duration

	stateMu            sync.RWMutex
	running            bool
	terminalErr        error
	configurationError error
}

func NewConsumer(cfg config.KafkaConfig, topic string, handler MessageHandler, logger *slog.Logger, options ...ConsumerOption) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}

	dialer, configurationError := NewKafkaDialer(cfg)
	readerConfig := kafka.ReaderConfig{
		Brokers:  cfg.Brokers,
		GroupID:  cfg.GroupID,
		Topic:    topic,
		MinBytes: 10e3,
		MaxBytes: 10e6,
		Dialer:   dialer,
	}
	for _, option := range options {
		if option != nil {
			option(&readerConfig)
		}
	}

	maxAttempts := cfg.ConsumerMaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultConsumerAttempts
	}
	initialBackoff := cfg.ConsumerInitialBackoff
	if initialBackoff <= 0 {
		initialBackoff = time.Second
	}
	maxBackoff := cfg.ConsumerMaxBackoff
	if maxBackoff < initialBackoff {
		maxBackoff = 30 * time.Second
		if maxBackoff < initialBackoff {
			maxBackoff = initialBackoff
		}
	}

	consumer := &Consumer{
		reader:             kafka.NewReader(readerConfig),
		topic:              strings.TrimSpace(topic),
		logger:             logger,
		handler:            handler,
		maxAttempts:        maxAttempts,
		initialBackoff:     initialBackoff,
		maxBackoff:         maxBackoff,
		configurationError: configurationError,
	}
	if cfg.DeadLetterEnabled {
		suffix := strings.TrimSpace(cfg.DeadLetterTopicSuffix)
		if suffix == "" {
			suffix = ".dlq"
		}
		consumer.deadLetter = NewProducer(cfg, logger)
		consumer.dlqTopic = consumer.topic + suffix
	}
	return consumer
}

func (c *Consumer) Start(ctx context.Context) (returnErr error) {
	if c.configurationError != nil {
		return c.configurationError
	}
	c.setRunning(true, nil)
	defer func() {
		if returnErr != nil && ctx.Err() == nil {
			c.setRunning(false, returnErr)
			return
		}
		c.setRunning(false, nil)
	}()

	c.logger.Info("Starting Kafka consumer", "topic", c.topic, "dlq_topic", c.dlqTopic, "max_attempts", c.maxAttempts)
	backoff := time.Second
	for {
		msg, err := c.reader.FetchMessage(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				return nil
			}
			c.logger.Error("failed to read kafka message; retrying", "error", err, "backoff", backoff.String())
			if err := sleepWithContext(ctx, backoff); err != nil {
				return nil
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second

		if err := c.processMessage(ctx, msg); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
}

func (c *Consumer) processMessage(ctx context.Context, msg kafka.Message) error {
	messageCtx := otel.GetTextMapPropagator().Extract(ctx, newKafkaHeaderCarrier(&msg.Headers))
	var event Event
	if err := json.Unmarshal(msg.Value, &event); err != nil {
		if dlqErr := c.publishDeadLetter(messageCtx, msg, nil, "decode", err, 1); dlqErr != nil {
			return fmt.Errorf("decode kafka event at offset %d and publish DLQ: %w", msg.Offset, dlqErr)
		}
		return c.commit(ctx, msg)
	}

	attempts, handlerErr := retryWithLimit(ctx, c.maxAttempts, c.initialBackoff, c.maxBackoff, func(err error, attempt int, delay time.Duration) {
		c.logger.Error("failed to handle event; retrying before dead-lettering",
			"error", err,
			"event_id", event.EventID,
			"offset", msg.Offset,
			"attempt", attempt,
			"max_attempts", c.maxAttempts,
			"backoff", delay.String(),
		)
	}, func() error {
		return c.handler(messageCtx, event)
	})
	if handlerErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if dlqErr := c.publishDeadLetter(messageCtx, msg, &event, "handler", handlerErr, attempts); dlqErr != nil {
			return fmt.Errorf("handle event %s and publish DLQ: %w", event.EventID, dlqErr)
		}
	}

	if err := c.commit(ctx, msg); err != nil {
		return err
	}
	c.logger.Debug("Event processed successfully", "event_id", event.EventID, "dead_lettered", handlerErr != nil)
	return nil
}

// kafkaHeaderCarrier propagates only the fields selected by the configured
// OpenTelemetry propagator. Livento configures TraceContext without Baggage so
// tenant and user metadata never become broker headers implicitly.
type kafkaHeaderCarrier struct {
	headers *[]kafka.Header
}

func newKafkaHeaderCarrier(headers *[]kafka.Header) propagation.TextMapCarrier {
	return &kafkaHeaderCarrier{headers: headers}
}

func (c *kafkaHeaderCarrier) Get(key string) string {
	if c == nil || c.headers == nil {
		return ""
	}
	for index := len(*c.headers) - 1; index >= 0; index-- {
		header := (*c.headers)[index]
		if strings.EqualFold(header.Key, key) {
			return string(header.Value)
		}
	}
	return ""
}

func (c *kafkaHeaderCarrier) Set(key, value string) {
	if c == nil || c.headers == nil {
		return
	}
	headers := *c.headers
	filtered := headers[:0]
	for _, header := range headers {
		if !strings.EqualFold(header.Key, key) {
			filtered = append(filtered, header)
		}
	}
	*c.headers = append(filtered, kafka.Header{Key: key, Value: []byte(value)})
}

func (c *kafkaHeaderCarrier) Keys() []string {
	if c == nil || c.headers == nil {
		return nil
	}
	keys := make([]string, 0, len(*c.headers))
	for _, header := range *c.headers {
		keys = append(keys, header.Key)
	}
	return keys
}

func (c *Consumer) commit(ctx context.Context, msg kafka.Message) error {
	return retryUntilSuccess(ctx, time.Second, 30*time.Second, func(err error, delay time.Duration) {
		c.logger.Error("failed to commit message; retrying before fetching another record",
			"error", err,
			"offset", msg.Offset,
			"backoff", delay.String(),
		)
	}, func() error {
		return c.reader.CommitMessages(ctx, msg)
	})
}

func (c *Consumer) publishDeadLetter(ctx context.Context, msg kafka.Message, sourceEvent *Event, stage string, cause error, attempts int) error {
	if c.deadLetter == nil || c.dlqTopic == "" {
		return fmt.Errorf("dead-letter publishing is disabled after %s failure", stage)
	}

	sourceTopic := strings.TrimSpace(msg.Topic)
	if sourceTopic == "" {
		sourceTopic = c.topic
	}
	raw := msg.Value
	truncated := len(raw) > maxDeadLetterRawBytes
	if truncated {
		raw = raw[:maxDeadLetterRawBytes]
	}
	rawHash := sha256.Sum256(msg.Value)
	record := DeadLetterRecord{
		SourceTopic:       sourceTopic,
		SourcePartition:   msg.Partition,
		SourceOffset:      msg.Offset,
		FailureStage:      stage,
		FailureType:       fmt.Sprintf("%T", cause),
		Attempts:          attempts,
		RawValueBase64:    base64.StdEncoding.EncodeToString(raw),
		RawValueSHA256:    hex.EncodeToString(rawHash[:]),
		RawValueTruncated: truncated,
		FailedAt:          time.Now().UTC(),
	}
	tenantID := strings.TrimSpace(string(msg.Key))
	event := NewEvent(deadLetterEventType, deadLetterEventVersion, tenantID, record)
	event.EventID = deterministicDeadLetterID(sourceTopic, msg.Partition, msg.Offset)
	if sourceEvent != nil {
		record.SourceEventID = sourceEvent.EventID
		event.TenantID = sourceEvent.TenantID
		event.SessionID = sourceEvent.SessionID
		event.CorrelationID = sourceEvent.CorrelationID
		event.Payload = record
	}

	_, err := retryWithLimit(ctx, c.maxAttempts, c.initialBackoff, c.maxBackoff, func(err error, attempt int, delay time.Duration) {
		c.logger.Error("failed to publish dead-letter event; retrying",
			"error", err,
			"source_topic", sourceTopic,
			"source_partition", msg.Partition,
			"source_offset", msg.Offset,
			"attempt", attempt,
			"backoff", delay.String(),
		)
	}, func() error {
		return c.deadLetter.Publish(ctx, c.dlqTopic, event)
	})
	if err != nil {
		return err
	}
	c.logger.Warn("event moved to dead-letter topic",
		"source_topic", sourceTopic,
		"source_partition", msg.Partition,
		"source_offset", msg.Offset,
		"source_event_id", record.SourceEventID,
		"failure_stage", stage,
		"dlq_topic", c.dlqTopic,
	)
	return nil
}

func deterministicDeadLetterID(topic string, partition int, offset int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", topic, partition, offset)))
	return "dlq_" + hex.EncodeToString(sum[:16])
}

func retryWithLimit(
	ctx context.Context,
	maxAttempts int,
	initialBackoff time.Duration,
	maxBackoff time.Duration,
	onError func(error, int, time.Duration),
	operation func() error,
) (int, error) {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	if initialBackoff <= 0 {
		initialBackoff = time.Millisecond
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	backoff := initialBackoff
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err := operation()
		if err == nil {
			return attempt, nil
		}
		if attempt == maxAttempts {
			return attempt, err
		}
		if onError != nil {
			onError(err, attempt, backoff)
		}
		if err := sleepWithContext(ctx, backoff); err != nil {
			return attempt, err
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
	return maxAttempts, nil
}

func retryUntilSuccess(
	ctx context.Context,
	initialBackoff time.Duration,
	maxBackoff time.Duration,
	onError func(error, time.Duration),
	operation func() error,
) error {
	if initialBackoff <= 0 {
		initialBackoff = time.Millisecond
	}
	if maxBackoff < initialBackoff {
		maxBackoff = initialBackoff
	}
	backoff := initialBackoff
	for {
		if err := operation(); err == nil {
			return nil
		} else if onError != nil {
			onError(err, backoff)
		}
		if err := sleepWithContext(ctx, backoff); err != nil {
			return err
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Ready reports whether Start is running and has not terminated on a
// poison-message or DLQ failure.
func (c *Consumer) Ready() error {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.terminalErr != nil {
		return c.terminalErr
	}
	if !c.running {
		return errors.New("kafka consumer is not running")
	}
	return nil
}

func (c *Consumer) setRunning(running bool, terminalErr error) {
	c.stateMu.Lock()
	c.running = running
	c.terminalErr = terminalErr
	c.stateMu.Unlock()
}

func (c *Consumer) Close() error {
	var errs []error
	if c.reader != nil {
		if err := c.reader.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if c.deadLetter != nil {
		if err := c.deadLetter.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
