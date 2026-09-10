package domain

import "time"

const (
	TopicChatMessageReceived = "livestream.chat.message.received"
	TopicChatMessageApproved = "livestream.chat.message.approved"
	ChatEventVersion         = "1.0"
)

// NormalizedChatMessage is the platform-neutral chat contract produced by the
// platform connector. Keep this contract additive so approved events remain
// compatible with downstream AI consumers.
type NormalizedChatMessage struct {
	EventID           string         `json:"event_id,omitempty"`
	RequestID         string         `json:"request_id,omitempty"`
	CorrelationID     string         `json:"correlation_id,omitempty"`
	IdempotencyKey    string         `json:"idempotency_key"`
	TenantID          string         `json:"tenant_id"`
	SessionID         string         `json:"session_id"`
	StreamID          string         `json:"stream_id"`
	Platform          string         `json:"platform"`
	Source            string         `json:"source,omitempty"`
	PlatformMessageID string         `json:"platform_message_id"`
	MessageID         string         `json:"message_id"`
	UserID            string         `json:"user_id,omitempty"`
	UserName          string         `json:"user_name,omitempty"`
	Message           string         `json:"message"`
	NormalizedText    string         `json:"normalized_text,omitempty"`
	Language          string         `json:"language,omitempty"`
	ReceivedAt        time.Time      `json:"received_at"`
	Metadata          map[string]any `json:"metadata,omitempty"`
}
