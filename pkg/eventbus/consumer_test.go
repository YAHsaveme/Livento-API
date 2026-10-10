package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/livento/livento/pkg/config"
)

type stubMessageReader struct {
	committed []kafka.Message
	commitErr error
}

func (r *stubMessageReader) FetchMessage(context.Context) (kafka.Message, error) {
	return kafka.Message{}, context.Canceled
}

func (r *stubMessageReader) CommitMessages(_ context.Context, messages ...kafka.Message) error {
	if r.commitErr != nil {
		return r.commitErr
	}
	r.committed = append(r.committed, messages...)
	return nil
}

func (*stubMessageReader) Config() kafka.ReaderConfig { return kafka.ReaderConfig{} }

func (*stubMessageReader) Close() error { return nil }

type publishedDeadLetter struct {
	topic string
	event Event
}

type stubDeadLetterPublisher struct {
	items []publishedDeadLetter
	err   error
}

func (p *stubDeadLetterPublisher) Publish(_ context.Context, topic string, event Event) error {
	if p.err != nil {
		return p.err
	}
	p.items = append(p.items, publishedDeadLetter{topic: topic, event: event})
	return nil
}

func (*stubDeadLetterPublisher) Close() error { return nil }

func testConsumer(reader messageReader, dlq deadLetterPublisher, handler MessageHandler) *Consumer {
	return &Consumer{
		reader: reader, topic: "livestream.chat.message.received",
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), handler: handler,
		deadLetter: dlq, dlqTopic: "livestream.chat.message.received.dlq",
		maxAttempts: 3, initialBackoff: time.Millisecond, maxBackoff: time.Millisecond,
	}
}

func TestNewConsumerWithStartAtLatest(t *testing.T) {
	consumer := NewConsumer(
		config.KafkaConfig{Brokers: []string{"localhost:9092"}, GroupID: "realtime-instance"},
		"stream.events",
		func(context.Context, Event) error { return nil },
		nil,
		WithStartAtLatest(),
	)
	defer consumer.Close()

	if got := consumer.reader.Config().StartOffset; got != kafka.LastOffset {
		t.Fatalf("start offset = %d, want %d", got, kafka.LastOffset)
	}
}

func TestNewConsumerWatchesPartitionChangesOnlyWhenAsked(t *testing.T) {
	handler := func(context.Context, Event) error { return nil }
	cfgKafka := config.KafkaConfig{Brokers: []string{"localhost:9092"}, GroupID: "moderation-chat-gate"}
	plain := NewConsumer(cfgKafka, "livestream.chat.message.received", handler, nil)
	defer plain.Close()
	if plain.reader.Config().WatchPartitionChanges {
		t.Fatalf("partition watching must be opt-in")
	}
	watched := NewConsumer(cfgKafka, "livestream.chat.message.received", handler, nil, WithPartitionWatch())
	defer watched.Close()
	cfg := watched.reader.Config()
	if !cfg.WatchPartitionChanges || cfg.PartitionWatchInterval <= 0 {
		t.Fatalf("consumer must rebalance when the topic gains partitions: %+v", cfg)
	}
}

func TestRetryUntilSuccessDoesNotAdvancePastHandlerFailure(t *testing.T) {
	attempts := 0
	err := retryUntilSuccess(context.Background(), time.Millisecond, time.Millisecond, nil, func() error {
		attempts++
		if attempts < 3 {
			return errors.New("temporary failure")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retryUntilSuccess() error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestRetryUntilSuccessStopsOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	err := retryUntilSuccess(ctx, time.Millisecond, time.Millisecond, nil, func() error {
		attempts++
		cancel()
		return errors.New("permanent failure")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestConsumerMovesPoisonJSONToDLQBeforeCommit(t *testing.T) {
	reader := &stubMessageReader{}
	dlq := &stubDeadLetterPublisher{}
	consumer := testConsumer(reader, dlq, func(context.Context, Event) error {
		t.Fatal("handler must not receive malformed JSON")
		return nil
	})
	message := kafka.Message{
		Topic: "livestream.chat.message.received", Partition: 2, Offset: 41,
		Key: []byte("tenant-1"), Value: []byte(`{"broken"`),
	}

	if err := consumer.processMessage(context.Background(), message); err != nil {
		t.Fatalf("processMessage() error = %v", err)
	}
	if len(dlq.items) != 1 || dlq.items[0].topic != "livestream.chat.message.received.dlq" {
		t.Fatalf("dead letters = %#v", dlq.items)
	}
	if len(reader.committed) != 1 || reader.committed[0].Offset != message.Offset {
		t.Fatalf("committed = %#v, want poison offset committed after DLQ", reader.committed)
	}
	record, ok := dlq.items[0].event.Payload.(DeadLetterRecord)
	if !ok || record.FailureStage != "decode" || record.SourcePartition != 2 || record.SourceOffset != 41 || record.RawValueSHA256 == "" {
		t.Fatalf("dead-letter payload = %#v", dlq.items[0].event.Payload)
	}
	if dlq.items[0].event.EventID != deterministicDeadLetterID(message.Topic, message.Partition, message.Offset) {
		t.Fatalf("dead-letter event id = %q", dlq.items[0].event.EventID)
	}
}

func TestConsumerExtractsTraceContextFromKafkaHeaders(t *testing.T) {
	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer otel.SetTextMapPropagator(previous)

	var received trace.SpanContext
	consumer := testConsumer(&stubMessageReader{}, &stubDeadLetterPublisher{}, func(ctx context.Context, _ Event) error {
		received = trace.SpanContextFromContext(ctx)
		return nil
	})
	event := NewEvent("stream.started", "1.0", "tenant-1", map[string]string{"stream_id": "stream-1"})
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	message := kafka.Message{
		Topic: "stream.events",
		Value: raw,
		Headers: []kafka.Header{{
			Key: "traceparent", Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"),
		}},
	}
	if err := consumer.processMessage(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if !received.IsValid() || !received.IsRemote() || received.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("received span context = %#v", received)
	}
}

func TestKafkaHeaderCarrierReplacesTraceHeaderCaseInsensitively(t *testing.T) {
	headers := []kafka.Header{
		{Key: "Traceparent", Value: []byte("old")},
		{Key: "content-type", Value: []byte("application/json")},
	}
	carrier := newKafkaHeaderCarrier(&headers)
	carrier.Set("traceparent", "new")

	if got := carrier.Get("TRACEPARENT"); got != "new" {
		t.Fatalf("traceparent = %q, want new", got)
	}
	if len(headers) != 2 || string(headers[0].Value) != "application/json" {
		t.Fatalf("headers = %#v, want unrelated header preserved", headers)
	}
}

func TestConsumerRetriesPermanentHandlerFailureThenDLQsAndCommits(t *testing.T) {
	reader := &stubMessageReader{}
	dlq := &stubDeadLetterPublisher{}
	attempts := 0
	consumer := testConsumer(reader, dlq, func(context.Context, Event) error {
		attempts++
		return errors.New("permanent failure")
	})
	event := NewEvent("livestream.chat.message.received", "1.0", "tenant-1", map[string]any{"message": "xin chào"})
	event.EventID = "event-1"
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	message := kafka.Message{Topic: "livestream.chat.message.received", Partition: 0, Offset: 9, Key: []byte("tenant-1"), Value: raw}

	if err := consumer.processMessage(context.Background(), message); err != nil {
		t.Fatalf("processMessage() error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("handler attempts = %d, want 3", attempts)
	}
	if len(dlq.items) != 1 || len(reader.committed) != 1 {
		t.Fatalf("DLQ/commit count = %d/%d, want 1/1", len(dlq.items), len(reader.committed))
	}
	record, ok := dlq.items[0].event.Payload.(DeadLetterRecord)
	if !ok || record.SourceEventID != "event-1" || record.FailureStage != "handler" || record.Attempts != 3 {
		t.Fatalf("dead-letter payload = %#v", dlq.items[0].event.Payload)
	}
}

func TestConsumerDoesNotCommitWhenDLQPublishFails(t *testing.T) {
	reader := &stubMessageReader{}
	dlq := &stubDeadLetterPublisher{err: errors.New("kafka unavailable")}
	consumer := testConsumer(reader, dlq, func(context.Context, Event) error { return nil })
	message := kafka.Message{Topic: "topic", Partition: 0, Offset: 1, Value: []byte(`not-json`)}

	if err := consumer.processMessage(context.Background(), message); err == nil {
		t.Fatal("processMessage() error = nil, want DLQ failure")
	}
	if len(reader.committed) != 0 {
		t.Fatalf("committed = %#v, want no commit when DLQ failed", reader.committed)
	}
}

func TestRetryWithLimitStopsAtConfiguredAttempt(t *testing.T) {
	attempts, err := retryWithLimit(context.Background(), 4, time.Millisecond, time.Millisecond, nil, func() error {
		return errors.New("permanent")
	})
	if err == nil || attempts != 4 {
		t.Fatalf("retryWithLimit() = (%d, %v), want 4 attempts and error", attempts, err)
	}
}

func TestConsumerReadyReflectsTerminalFailure(t *testing.T) {
	consumer := testConsumer(&stubMessageReader{}, &stubDeadLetterPublisher{}, func(context.Context, Event) error { return nil })
	consumer.setRunning(true, nil)
	if err := consumer.Ready(); err != nil {
		t.Fatalf("Ready() while running error = %v", err)
	}
	want := errors.New("dead-letter unavailable")
	consumer.setRunning(false, want)
	if err := consumer.Ready(); !errors.Is(err, want) {
		t.Fatalf("Ready() error = %v, want terminal failure", err)
	}
}
