package consumer

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/segmentio/kafka-go"
)

type fakeReader struct {
	messages  []kafka.Message
	committed []kafka.Message
}

func (r *fakeReader) FetchMessage(context.Context) (kafka.Message, error) {
	if len(r.messages) == 0 {
		return kafka.Message{}, io.EOF
	}
	message := r.messages[0]
	r.messages = r.messages[1:]
	return message, nil
}
func (r *fakeReader) CommitMessages(_ context.Context, messages ...kafka.Message) error {
	r.committed = append(r.committed, messages...)
	return nil
}
func (*fakeReader) Close() error { return nil }

type fakeIngestor struct{ err error }

func (i fakeIngestor) Ingest(context.Context, eventbus.Event, domain.KafkaMetadata) error {
	return i.err
}

type fakeDLQ struct{ count int }

func (d *fakeDLQ) Publish(context.Context, kafka.Message, error) error { d.count++; return nil }

func TestRunnerCommitsOnlyAfterSuccessfulIngestion(t *testing.T) {
	payload := []byte(`{"event_id":"evt-1","event_type":"stream.session.started","tenant_id":"tenant-1","occurred_at":"2026-07-11T00:00:00Z","payload":{}}`)
	reader := &fakeReader{messages: []kafka.Message{{Topic: "stream.session.started", Offset: 4, Value: payload}}}
	err := NewRunner(reader, fakeIngestor{}, nil, nil).Run(context.Background())
	if !errors.Is(err, io.EOF) || len(reader.committed) != 1 {
		t.Fatalf("err=%v committed=%d", err, len(reader.committed))
	}
}

func TestRunnerDoesNotCommitFailedIngestion(t *testing.T) {
	payload := []byte(`{"event_id":"evt-1","event_type":"ai.usage.reported","tenant_id":"tenant-1","occurred_at":"2026-07-11T00:00:00Z","payload":{}}`)
	reader := &fakeReader{messages: []kafka.Message{{Value: payload, Time: time.Now()}}}
	err := NewRunner(reader, fakeIngestor{err: errors.New("ClickHouse unavailable")}, nil, nil).Run(context.Background())
	if err == nil || len(reader.committed) != 0 {
		t.Fatalf("err=%v committed=%d", err, len(reader.committed))
	}
}

func TestRunnerDeadLettersMalformedEvents(t *testing.T) {
	reader := &fakeReader{messages: []kafka.Message{{Value: []byte("not-json")}}}
	dlq := &fakeDLQ{}
	_ = NewRunner(reader, fakeIngestor{}, dlq, nil).Run(context.Background())
	if dlq.count != 1 || len(reader.committed) != 1 {
		t.Fatalf("dlq=%d committed=%d", dlq.count, len(reader.committed))
	}
}
