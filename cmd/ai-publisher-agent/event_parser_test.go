package main

import (
	"testing"

	"github.com/livento/livento/pkg/eventbus"
)

func TestSessionIDFromEventPrefersCanonicalTopLevelField(t *testing.T) {
	event := eventbus.Event{SessionID: "session-canonical", Payload: map[string]any{"session_id": "session-legacy"}}
	if got := sessionIDFromEvent(event); got != "session-canonical" {
		t.Fatalf("expected canonical session id, got %q", got)
	}
}

func TestSessionIDFromEventSupportsLegacyPayload(t *testing.T) {
	event := eventbus.Event{Payload: map[string]any{"session_id": "session-legacy"}}
	if got := sessionIDFromEvent(event); got != "session-legacy" {
		t.Fatalf("expected legacy session id, got %q", got)
	}
}

func TestSessionIDFromEventReturnsEmptyForMissingID(t *testing.T) {
	if got := sessionIDFromEvent(eventbus.Event{Payload: map[string]any{"status": "ready"}}); got != "" {
		t.Fatalf("expected empty session id, got %q", got)
	}
}
