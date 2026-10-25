package consumer

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

// live_follow.* arrives as ai.runtime.live_follow.* inside the control topic: no allowlist drops it, the nested event
// (source_event_id, stream_epoch, follow_sequence, unknown fields) is untouched, and another tenant or session never
// receives it.
func TestRelayDeliversLiveFollowEventsOnlyToTheirSession(t *testing.T) {
	hub := broker.NewHub(broker.Options{SubscriberBuffer: 4, ReplayLimit: 4})
	own, _, _ := hub.Subscribe(domain.SubscriptionFilter{TenantID: "tenant-1", SessionID: "sess-1"})
	otherTenant, _, _ := hub.Subscribe(domain.SubscriptionFilter{TenantID: "tenant-2", SessionID: "sess-1"})
	otherSession, _, _ := hub.Subscribe(domain.SubscriptionFilter{TenantID: "tenant-1", SessionID: "sess-2"})
	defer own.Close()
	defer otherTenant.Close()
	defer otherSession.Close()

	inner := map[string]any{
		"type": "live_follow.turn.completed", "source_event_id": "turn:t1:completed:1", "stream_epoch": "ep-1",
		"follow_sequence": float64(18), "future_field": "kept",
	}
	relay := NewRelayWithOptions(hub, nil, RelayOptions{DedupeWindow: 8})
	if _, err := relay.HandleTopic(context.Background(), domain.TopicAIRuntimeControlEvent, eventbus.Event{
		EventID: "evt-lf", EventType: "ai.runtime.live_follow.turn.completed", TenantID: "tenant-1", SessionID: "sess-1",
		Payload: map[string]any{"ai_session_id": "rt-1", "event": inner},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-own.C:
		event, _ := got.Payload["event"].(map[string]any)
		if got.EventType != "ai.runtime.live_follow.turn.completed" || event["source_event_id"] != "turn:t1:completed:1" ||
			event["stream_epoch"] != "ep-1" || event["follow_sequence"] != float64(18) || event["future_field"] != "kept" {
			t.Fatalf("event changed: %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("live-follow event was not delivered")
	}
	for name, sub := range map[string]*broker.Subscription{"other tenant": otherTenant, "other session": otherSession} {
		select {
		case got := <-sub.C:
			t.Fatalf("%s received %#v", name, got)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
