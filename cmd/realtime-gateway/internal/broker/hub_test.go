package broker

import (
	"testing"
	"time"

	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
)

func TestHubPublishesToMatchingSessionSubscribers(t *testing.T) {
	hub := NewHub(Options{SubscriberBuffer: 4, ReplayLimit: 4})
	sub, _, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:  "tenant-1",
		SessionID: "sess-1",
		Replay:    true,
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	result, err := hub.Publish(testEvent("evt-1", "tenant-1", "sess-1", domain.TopicChatMessageReceived))
	if err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	if result.Delivered != 1 || result.Dropped != 0 {
		t.Fatalf("result = %#v, want delivered=1 dropped=0", result)
	}

	select {
	case got := <-sub.C:
		if got.EventID != "evt-1" {
			t.Fatalf("event id = %s, want evt-1", got.EventID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
	}
}

func TestHubDoesNotCrossTenantOrSession(t *testing.T) {
	hub := NewHub(Options{SubscriberBuffer: 4, ReplayLimit: 4})
	sub, _, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:  "tenant-1",
		SessionID: "sess-1",
		Replay:    true,
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	if _, err := hub.Publish(testEvent("evt-1", "tenant-2", "sess-1", domain.TopicChatMessageReceived)); err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	if _, err := hub.Publish(testEvent("evt-2", "tenant-1", "sess-2", domain.TopicChatMessageReceived)); err != nil {
		t.Fatalf("Publish() error = %v", err)
	}

	select {
	case got := <-sub.C:
		t.Fatalf("unexpected event delivered: %#v", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestHubReplaysEventsAfterLastEventID(t *testing.T) {
	hub := NewHub(Options{SubscriberBuffer: 4, ReplayLimit: 4})
	for _, eventID := range []string{"evt-1", "evt-2", "evt-3"} {
		if _, err := hub.Publish(testEvent(eventID, "tenant-1", "sess-1", domain.TopicAIArtifactReady)); err != nil {
			t.Fatalf("Publish(%s) error = %v", eventID, err)
		}
	}

	sub, replay, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:    "tenant-1",
		SessionID:   "sess-1",
		LastEventID: "evt-1",
		Replay:      true,
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	if replay.GapDetected {
		t.Fatalf("gap detected = true, want false")
	}
	if replay.ReplayedEvents != 2 {
		t.Fatalf("replay count = %d, want 2", replay.ReplayedEvents)
	}
	if replay.Events[0].EventID != "evt-2" || replay.Events[1].EventID != "evt-3" {
		t.Fatalf("replay ids = %s,%s; want evt-2,evt-3", replay.Events[0].EventID, replay.Events[1].EventID)
	}
}

func TestHubReportsReplayGapWhenLastEventIDExpired(t *testing.T) {
	hub := NewHub(Options{SubscriberBuffer: 4, ReplayLimit: 2})
	for _, eventID := range []string{"evt-1", "evt-2", "evt-3"} {
		if _, err := hub.Publish(testEvent(eventID, "tenant-1", "sess-1", domain.TopicAIArtifactReady)); err != nil {
			t.Fatalf("Publish(%s) error = %v", eventID, err)
		}
	}

	sub, replay, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:    "tenant-1",
		SessionID:   "sess-1",
		LastEventID: "evt-1",
		Replay:      true,
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	if !replay.GapDetected {
		t.Fatalf("gap detected = false, want true")
	}
	if !replay.ReplayUnavailable {
		t.Fatalf("replay unavailable = false, want true")
	}
	if replay.OldestEventID != "evt-2" || replay.NewestEventID != "evt-3" {
		t.Fatalf("available ids = %s..%s, want evt-2..evt-3", replay.OldestEventID, replay.NewestEventID)
	}
	if replay.ReplayedEvents != 2 {
		t.Fatalf("replayed events = %d, want 2", replay.ReplayedEvents)
	}
}

func TestHubDropsForSlowSubscriber(t *testing.T) {
	hub := NewHub(Options{SubscriberBuffer: 1, ReplayLimit: 4})
	sub, _, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:  "tenant-1",
		SessionID: "sess-1",
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	if _, err := hub.Publish(testEvent("evt-1", "tenant-1", "sess-1", domain.TopicAIFrameReady)); err != nil {
		t.Fatalf("Publish(evt-1) error = %v", err)
	}
	result, err := hub.Publish(testEvent("evt-2", "tenant-1", "sess-1", domain.TopicAIFrameReady))
	if err != nil {
		t.Fatalf("Publish(evt-2) error = %v", err)
	}
	if result.Delivered != 0 || result.Dropped != 1 {
		t.Fatalf("result = %#v, want delivered=0 dropped=1", result)
	}
}

func TestHubFiltersEventTypes(t *testing.T) {
	hub := NewHub(Options{SubscriberBuffer: 4, ReplayLimit: 4})
	sub, _, err := hub.Subscribe(domain.SubscriptionFilter{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		EventTypes: domain.NewEventTypeSet([]string{domain.TopicAIResponseReceived}),
	})
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()

	if _, err := hub.Publish(testEvent("evt-1", "tenant-1", "sess-1", domain.TopicAIArtifactReady)); err != nil {
		t.Fatalf("Publish(evt-1) error = %v", err)
	}
	if _, err := hub.Publish(testEvent("evt-2", "tenant-1", "sess-1", domain.TopicAIResponseReceived)); err != nil {
		t.Fatalf("Publish(evt-2) error = %v", err)
	}

	select {
	case got := <-sub.C:
		if got.EventID != "evt-2" {
			t.Fatalf("event id = %s, want evt-2", got.EventID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for filtered event")
	}
}

func testEvent(eventID, tenantID, sessionID, eventType string) domain.Event {
	return domain.Event{
		EventID:      eventID,
		EventType:    eventType,
		EventVersion: domain.DefaultEventVersion,
		TenantID:     tenantID,
		SessionID:    sessionID,
		OccurredAt:   time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"value": eventID,
		},
	}
}
