package consumer

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

func TestSubscriberHandleRelaysEventToHubAndRecordsStats(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	sub, _, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:  "tenant-1",
		SessionID: "sess-1",
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	subscriber := NewSubscriber(SubscriberOptions{
		Enabled: true,
		Topics:  []string{domain.TopicChatMessageReceived},
		Relay:   NewRelayWithOptions(hub, nil, RelayOptions{DedupeWindow: 8}),
	})

	err = subscriber.Handle(context.Background(), domain.TopicChatMessageReceived, eventbus.Event{
		EventID:   "evt-1",
		EventType: domain.TopicChatMessageReceived,
		TenantID:  "tenant-1",
		SessionID: "sess-1",
		Payload:   map[string]any{"message": "hello"},
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}

	select {
	case got := <-sub.C:
		if got.EventID != "evt-1" {
			t.Fatalf("event id = %s, want evt-1", got.EventID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for subscriber event")
	}

	stats := subscriber.Stats()
	if stats.Received != 1 || stats.Relayed != 1 || stats.Invalid != 0 || stats.Duplicates != 0 {
		t.Fatalf("stats = %#v, want received=1 relayed=1", stats)
	}
	if stats.Topics[domain.TopicChatMessageReceived].LastEventID != "evt-1" {
		t.Fatalf("topic stats = %#v, want last event evt-1", stats.Topics[domain.TopicChatMessageReceived])
	}
}

func TestSubscriberRecordsInvalidAndDuplicateEvents(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	subscriber := NewSubscriber(SubscriberOptions{
		Enabled: true,
		Topics:  []string{domain.TopicAIArtifactReady},
		Relay:   NewRelayWithOptions(hub, nil, RelayOptions{DedupeWindow: 8}),
	})

	_ = subscriber.Handle(context.Background(), domain.TopicAIArtifactReady, eventbus.Event{
		EventID:   "invalid-1",
		EventType: domain.TopicAIArtifactReady,
	})
	valid := eventbus.Event{
		EventID:   "evt-1",
		EventType: domain.TopicAIArtifactReady,
		TenantID:  "tenant-1",
		SessionID: "sess-1",
	}
	_ = subscriber.Handle(context.Background(), domain.TopicAIArtifactReady, valid)
	_ = subscriber.Handle(context.Background(), domain.TopicAIArtifactReady, valid)

	stats := subscriber.Stats()
	if stats.Received != 3 || stats.Relayed != 1 || stats.Invalid != 1 || stats.Duplicates != 1 {
		t.Fatalf("stats = %#v, want received=3 relayed=1 invalid=1 duplicate=1", stats)
	}
	topicStats := stats.Topics[domain.TopicAIArtifactReady]
	if topicStats.Invalid != 1 || topicStats.Duplicates != 1 || topicStats.Relayed != 1 {
		t.Fatalf("topic stats = %#v, want invalid=1 duplicate=1 relayed=1", topicStats)
	}
}

func TestSubscriberStartRejectsMissingFactoryWhenEnabled(t *testing.T) {
	subscriber := NewSubscriber(SubscriberOptions{
		Enabled: true,
		Topics:  []string{domain.TopicAIResponseReceived},
		Relay:   NewRelayWithOptions(broker.NewHub(broker.Options{}), nil, RelayOptions{}),
	})

	err := subscriber.Start(context.Background())
	if err != ErrSubscriberMisconfigured {
		t.Fatalf("Start() error = %v, want ErrSubscriberMisconfigured", err)
	}
}
