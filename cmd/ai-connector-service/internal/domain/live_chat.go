package domain

import (
	"errors"
	"fmt"
	"time"
)

const (
	TopicChatMessageApproved      = "livestream.chat.message.approved"
	TopicChatMessageReceived      = "livestream.chat.message.received"
	TopicChatMessageReceivedAlias = "chat.message.received"
	LiveChatInputType             = "chat_message"
)

// Delivery outcome vocabulary shared with the AI Runtime. These values are
// propagated verbatim: an outcome is never flattened into accepted or
// rejected, because the consumer decides retryability from it.
const (
	LiveChatDeliveryStatusAccepted       = "accepted"
	LiveChatDeliveryStatusRouted         = "routed"
	LiveChatDeliveryStatusConsumed       = "consumed"
	LiveChatDeliveryStatusNotReady       = "not_ready"
	LiveChatDeliveryStatusNonDeliverable = "non_deliverable"
	LiveChatDeliveryStatusRejected       = "rejected"
	LiveChatDeliveryStatusDuplicate      = "duplicate"
	// LiveChatDeliveryStatusUnknown marks a response that carried no
	// per-event truth. Absence of truth is never treated as acceptance.
	LiveChatDeliveryStatusUnknown = "unknown"
)

var (
	ErrLiveChatInputSkipped = errors.New("live chat input skipped")
	// ErrLiveChatDeliveryRetryable marks an unresolved delivery outcome that
	// must not be acknowledged as delivered.
	ErrLiveChatDeliveryRetryable = errors.New("live chat delivery outcome is unresolved")
	// ErrLiveChatRetryExhausted marks a terminal, audited outcome: the
	// bounded attempts for one stable identity are used up.
	ErrLiveChatRetryExhausted = errors.New("live chat delivery retries exhausted")
)

// LiveChatRetryableError reports an unresolved delivery outcome. The consumer
// returns it so the broker retries and, at the bound, dead-letters the item —
// audited rather than silently dropped.
type LiveChatRetryableError struct {
	Status string
	Reason string
}

func (e *LiveChatRetryableError) Error() string {
	return fmt.Sprintf("live chat delivery is unresolved: status=%s reason=%s", e.Status, e.Reason)
}

func (e *LiveChatRetryableError) Unwrap() error { return ErrLiveChatDeliveryRetryable }

// LiveChatRetryExhaustedError reports that the bounded delivery attempts for
// one stable identity ran out. The identity is not retried again automatically.
type LiveChatRetryExhaustedError struct {
	Attempts int
	Cause    error
}

func (e *LiveChatRetryExhaustedError) Error() string {
	return fmt.Sprintf("live chat delivery exhausted after %d attempt(s): %v", e.Attempts, e.Cause)
}

func (e *LiveChatRetryExhaustedError) Unwrap() error { return ErrLiveChatRetryExhausted }

// IsLiveChatStatusRetryable reports whether a delivery outcome is unresolved.
// Absent truth is retryable on purpose: unknown work is never reported as
// delivered, and the stable identity still allows a later attempt to succeed.
func IsLiveChatStatusRetryable(status string) bool {
	switch status {
	case LiveChatDeliveryStatusNotReady, LiveChatDeliveryStatusUnknown:
		return true
	default:
		return false
	}
}

// IsLiveChatStatusNonDeliverable reports an outcome the Runtime refused
// outright. Retrying cannot change it, so the stable identity is closed as
// non_deliverable — carrying the Runtime's own reason — instead of completed.
// A completed identity claims the work was delivered, which is exactly the
// lie this whole task exists to remove.
func IsLiveChatStatusNonDeliverable(status string) bool {
	switch status {
	case LiveChatDeliveryStatusRejected, LiveChatDeliveryStatusNonDeliverable:
		return true
	default:
		return false
	}
}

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
	// Reason is the Runtime's own explanation for a non-success outcome. It is
	// propagated verbatim so a rejected or non_deliverable event keeps the
	// truth about why, rather than being flattened into a bare status.
	Reason string `json:"reason,omitempty"`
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
	// Attempts is the number of transport attempts spent on this identity.
	Attempts int `json:"attempts,omitempty"`
}
