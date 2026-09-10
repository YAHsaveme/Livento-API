package eventbus

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/pkg/config"
	"github.com/segmentio/kafka-go"
)

func TestNewEventPopulatesEnvelope(t *testing.T) {
	before := time.Now().UTC()
	payload := map[string]string{"stream_id": "stream-1"}

	event := NewEvent("stream.started", "v1", "tenant-1", payload)

	if _, err := uuid.Parse(event.EventID); err != nil {
		t.Fatalf("event id is not a UUID: %q", event.EventID)
	}
	if event.EventType != "stream.started" {
		t.Fatalf("event type = %q, want stream.started", event.EventType)
	}
	if event.EventVersion != "v1" {
		t.Fatalf("event version = %q, want v1", event.EventVersion)
	}
	if event.TenantID != "tenant-1" {
		t.Fatalf("tenant id = %q, want tenant-1", event.TenantID)
	}
	if event.Payload == nil {
		t.Fatal("payload should be set")
	}
	if event.OccurredAt.Before(before) || event.OccurredAt.After(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("occurred_at = %s, outside expected range", event.OccurredAt)
	}
	if event.OccurredAt.Location() != time.UTC {
		t.Fatalf("occurred_at location = %s, want UTC", event.OccurredAt.Location())
	}
}

func TestProducerRequiresAllInSyncReplicas(t *testing.T) {
	producer := NewProducer(config.KafkaConfig{Brokers: []string{"localhost:9092"}}, slog.Default())
	defer producer.Close()

	if producer.writer.RequiredAcks != kafka.RequireAll {
		t.Fatalf("RequiredAcks = %v, want RequireAll", producer.writer.RequiredAcks)
	}
	if producer.writer.Async {
		t.Fatal("producer must stay synchronous so publish errors are observable")
	}
}
