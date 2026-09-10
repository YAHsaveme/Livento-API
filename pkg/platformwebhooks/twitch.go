package platformwebhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	TwitchMessageIDHeader        = "Twitch-Eventsub-Message-Id"
	TwitchMessageTimestampHeader = "Twitch-Eventsub-Message-Timestamp"
	TwitchMessageSignatureHeader = "Twitch-Eventsub-Message-Signature"
	TwitchMessageTypeHeader      = "Twitch-Eventsub-Message-Type"

	TwitchMessageTypeVerification = "webhook_callback_verification"
	TwitchMessageTypeNotification = "notification"
	TwitchMessageTypeRevocation   = "revocation"
)

const twitchMessageMaxAge = 10 * time.Minute

type TwitchEventSubEnvelope struct {
	Challenge    string `json:"challenge,omitempty"`
	Subscription struct {
		ID        string            `json:"id"`
		Status    string            `json:"status"`
		Type      string            `json:"type"`
		Version   string            `json:"version"`
		Condition map[string]string `json:"condition"`
	} `json:"subscription"`
	Event map[string]any `json:"event,omitempty"`
}

type TwitchChatMessage struct {
	BroadcasterUserID string
	ChatterUserID     string
	ChatterUserLogin  string
	ChatterUserName   string
	MessageID         string
	Text              string
	MessageType       string
	Color             string
	Badges            []any
}

func ParseTwitchEventSub(raw []byte) (*TwitchEventSubEnvelope, map[string]any, error) {
	var envelope TwitchEventSubEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, nil, fmt.Errorf("parse Twitch EventSub payload: %w", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, fmt.Errorf("parse Twitch EventSub payload map: %w", err)
	}
	return &envelope, payload, nil
}

func VerifyTwitchEventSubSignature(secret, messageID, timestamp, signature string, raw []byte, now time.Time) error {
	secret = strings.TrimSpace(secret)
	messageID = strings.TrimSpace(messageID)
	timestamp = strings.TrimSpace(timestamp)
	signature = strings.TrimSpace(signature)
	if secret == "" {
		return fmt.Errorf("Twitch EventSub secret is required")
	}
	if messageID == "" || timestamp == "" || signature == "" {
		return fmt.Errorf("missing Twitch EventSub signature headers")
	}
	if !strings.HasPrefix(signature, "sha256=") {
		return fmt.Errorf("invalid Twitch EventSub signature scheme")
	}
	createdAt, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return fmt.Errorf("invalid Twitch EventSub timestamp")
	}
	now = now.UTC()
	if createdAt.Before(now.Add(-twitchMessageMaxAge)) || createdAt.After(now.Add(time.Minute)) {
		return fmt.Errorf("stale Twitch EventSub message")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(messageID + timestamp))
	_, _ = mac.Write(raw)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return fmt.Errorf("Twitch EventSub signature mismatch")
	}
	return nil
}

func TwitchEventType(envelope *TwitchEventSubEnvelope) string {
	if envelope == nil || strings.TrimSpace(envelope.Subscription.Type) == "" {
		return "twitch.eventsub"
	}
	return "twitch." + strings.TrimSpace(envelope.Subscription.Type)
}

func TwitchExternalAccountID(envelope *TwitchEventSubEnvelope) string {
	if envelope == nil {
		return ""
	}
	for _, key := range []string{"broadcaster_user_id", "to_broadcaster_user_id", "from_broadcaster_user_id", "user_id"} {
		if value, ok := envelope.Event[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	for _, key := range []string{"broadcaster_user_id", "to_broadcaster_user_id", "from_broadcaster_user_id"} {
		if value := strings.TrimSpace(envelope.Subscription.Condition[key]); value != "" {
			return value
		}
	}
	return ""
}

func ParseTwitchChatMessage(envelope *TwitchEventSubEnvelope) (*TwitchChatMessage, error) {
	if envelope == nil || strings.TrimSpace(envelope.Subscription.Type) != "channel.chat.message" {
		return nil, fmt.Errorf("Twitch EventSub payload is not a channel.chat.message notification")
	}
	message, _ := envelope.Event["message"].(map[string]any)
	parsed := &TwitchChatMessage{
		BroadcasterUserID: eventString(envelope.Event, "broadcaster_user_id"),
		ChatterUserID:     eventString(envelope.Event, "chatter_user_id"),
		ChatterUserLogin:  eventString(envelope.Event, "chatter_user_login"),
		ChatterUserName:   eventString(envelope.Event, "chatter_user_name"),
		MessageID:         eventString(envelope.Event, "message_id"),
		Text:              eventString(message, "text"),
		MessageType:       eventString(envelope.Event, "message_type"),
		Color:             eventString(envelope.Event, "color"),
	}
	if badges, ok := envelope.Event["badges"].([]any); ok {
		parsed.Badges = badges
	}
	if parsed.BroadcasterUserID == "" || parsed.MessageID == "" || strings.TrimSpace(parsed.Text) == "" {
		return nil, fmt.Errorf("Twitch chat notification is missing broadcaster_user_id, message_id, or message.text")
	}
	return parsed, nil
}

func eventString(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return strings.TrimSpace(value)
}
