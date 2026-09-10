package main

import (
	"encoding/json"
	"strings"

	"github.com/livento/livento/pkg/eventbus"
)

func sessionIDFromEvent(event eventbus.Event) string {
	if sessionID := strings.TrimSpace(event.SessionID); sessionID != "" {
		return sessionID
	}
	payloadBytes, err := json.Marshal(event.Payload)
	if err != nil {
		return ""
	}
	var payload struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.SessionID)
}
