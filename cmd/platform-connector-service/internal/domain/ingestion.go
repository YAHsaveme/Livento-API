package domain

import "time"

const (
	TopicChatMessageReceived = "livestream.chat.message.received"
	TopicScriptReceived      = "livestream.script.received"
	TopicAIMediaJobRequested = "ai.media.job.requested"
	EventVersion             = "1.0"
)

type ChatMessageRequest struct {
	EventID              string         `json:"event_id"`
	RequestID            string         `json:"request_id"`
	CorrelationID        string         `json:"correlation_id"`
	IdempotencyKey       string         `json:"idempotency_key"`
	TenantID             string         `json:"tenant_id"`
	SessionID            string         `json:"session_id"`
	StreamID             string         `json:"stream_id"`
	Platform             string         `json:"platform"`
	PlatformConnectionID string         `json:"platform_connection_id"`
	PlatformAccountID    string         `json:"platform_account_id"`
	PlatformMessageID    string         `json:"platform_message_id"`
	MessageID            string         `json:"message_id"`
	UserID               string         `json:"user_id"`
	UserName             string         `json:"user_name"`
	Message              string         `json:"message"`
	Text                 string         `json:"text"`
	Language             string         `json:"language"`
	Timestamp            string         `json:"timestamp"`
	Metadata             map[string]any `json:"metadata"`
}

type NormalizedChatMessage struct {
	EventID              string         `json:"event_id,omitempty"`
	RequestID            string         `json:"request_id,omitempty"`
	CorrelationID        string         `json:"correlation_id,omitempty"`
	IdempotencyKey       string         `json:"idempotency_key"`
	TenantID             string         `json:"tenant_id"`
	SessionID            string         `json:"session_id"`
	StreamID             string         `json:"stream_id"`
	Platform             string         `json:"platform"`
	Source               string         `json:"source"`
	PlatformConnectionID string         `json:"platform_connection_id,omitempty"`
	PlatformAccountID    string         `json:"platform_account_id,omitempty"`
	PlatformMessageID    string         `json:"platform_message_id"`
	MessageID            string         `json:"message_id"`
	UserID               string         `json:"user_id,omitempty"`
	UserName             string         `json:"user_name,omitempty"`
	Message              string         `json:"message"`
	NormalizedText       string         `json:"normalized_text"`
	Language             string         `json:"language,omitempty"`
	ReceivedAt           time.Time      `json:"received_at"`
	Metadata             map[string]any `json:"metadata,omitempty"`
}

type MediaJobRequest struct {
	RequestID      string         `json:"request_id"`
	CorrelationID  string         `json:"correlation_id"`
	IdempotencyKey string         `json:"idempotency_key"`
	TenantID       string         `json:"tenant_id"`
	UserID         string         `json:"user_id"`
	SessionID      string         `json:"session_id"`
	StreamID       string         `json:"stream_id"`
	ScriptID       string         `json:"script_id"`
	Script         string         `json:"script"`
	Language       string         `json:"language"`
	Style          string         `json:"style"`
	DurationMs     int            `json:"duration_ms"`
	OutputTypes    []string       `json:"output_types"`
	Metadata       map[string]any `json:"metadata"`
}

type NormalizedMediaJob struct {
	RequestID      string                `json:"request_id"`
	CorrelationID  string                `json:"correlation_id,omitempty"`
	IdempotencyKey string                `json:"idempotency_key"`
	TenantID       string                `json:"tenant_id"`
	UserID         string                `json:"user_id"`
	SessionID      string                `json:"session_id"`
	StreamID       string                `json:"stream_id"`
	ScriptID       string                `json:"script_id"`
	Input          MediaJobInput         `json:"input"`
	Generation     MediaGenerationConfig `json:"generation_config"`
	Metadata       map[string]any        `json:"metadata,omitempty"`
}

type MediaJobInput struct {
	Type     string `json:"type"`
	Language string `json:"language"`
	Script   string `json:"script"`
}

type MediaGenerationConfig struct {
	Style       string   `json:"style"`
	DurationMs  int      `json:"duration_ms,omitempty"`
	OutputTypes []string `json:"output_types"`
}

type IngestionResult struct {
	Status     string   `json:"status"`
	Duplicate  bool     `json:"duplicate"`
	RequestID  string   `json:"request_id,omitempty"`
	EventID    string   `json:"event_id,omitempty"`
	Topics     []string `json:"topics,omitempty"`
	Normalized any      `json:"normalized,omitempty"`
}
