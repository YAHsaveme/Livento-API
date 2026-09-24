package domain

import (
	"errors"
	"time"
)

const (
	TopicChatMessageApproved      = "livestream.chat.message.approved"
	TopicChatMessageReceived      = "livestream.chat.message.received"
	TopicChatMessageReceivedAlias = "chat.message.received"
	LiveChatInputType             = "chat_message"
)

var (
	ErrLiveChatInputSkipped = errors.New("live chat input skipped")
)

type NormalizedChatMessage struct {
	EventID           string         `json:"event_id,omitempty"`
	RequestID         string         `json:"request_id,omitempty"`
	CorrelationID     string         `json:"correlation_id,omitempty"`
	IdempotencyKey    string         `json:"idempotency_key"`
	TenantID          string         `json:"tenant_id"`
	SessionID         string         `json:"session_id"`
	StreamID          string         `json:"stream_id"`
	AISessionID       string         `json:"ai_session_id,omitempty"`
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

type LiveChatInput struct {
	Type              string         `json:"type"`
	Platform          string         `json:"platform"`
	PlatformMessageID string         `json:"platform_message_id"`
	MessageID         string         `json:"message_id,omitempty"`
	UserID            string         `json:"user_id,omitempty"`
	UserName          string         `json:"user_name,omitempty"`
	Message           string         `json:"message"`
	Language          string         `json:"language,omitempty"`
	ReceivedAt        time.Time      `json:"received_at,omitempty"`
	Metadata          map[string]any `json:"metadata,omitempty"`
}

type LiveChatOutputRequested struct {
	Text  bool `json:"text"`
	Audio bool `json:"audio"`
	Video bool `json:"video"`
}

type LiveChatInputRequest struct {
	ContractVersion    string                  `json:"contract_version,omitempty"`
	BusinessSessionID  string                  `json:"business_session_id,omitempty"`
	ConnectedAccountID string                  `json:"connected_account_id,omitempty"`
	ExternalSessionID  string                  `json:"external_session_id,omitempty"`
	SourceMessageID    string                  `json:"source_message_id,omitempty"`
	ModerationRef      string                  `json:"moderation_ref,omitempty"`
	RequestID          string                  `json:"request_id"`
	IdempotencyKey     string                  `json:"idempotency_key"`
	TenantID           string                  `json:"tenant_id"`
	TraceID            string                  `json:"trace_id,omitempty"`
	CallbackURL        string                  `json:"callback_url,omitempty"`
	StreamID           string                  `json:"stream_id"`
	Input              LiveChatInput           `json:"input"`
	OutputRequested    LiveChatOutputRequested `json:"output_requested"`
	Context            *AIContextEnvelope      `json:"context,omitempty"`
	Metadata           map[string]any          `json:"metadata,omitempty"`
}

type LiveChatInputResponse struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	AIJobID   string `json:"ai_job_id,omitempty"`
}

type LiveChatInputResult struct {
	Status         string                  `json:"status"`
	Reason         string                  `json:"reason,omitempty"`
	EventID        string                  `json:"event_id,omitempty"`
	RequestID      string                  `json:"request_id,omitempty"`
	IdempotencyKey string                  `json:"idempotency_key,omitempty"`
	TenantID       string                  `json:"tenant_id,omitempty"`
	SessionID      string                  `json:"session_id,omitempty"`
	AISessionID    string                  `json:"ai_session_id,omitempty"`
	AIJobID        string                  `json:"ai_job_id,omitempty"`
	Output         LiveChatOutputRequested `json:"output_requested,omitempty"`
}
