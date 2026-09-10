package domain

import (
	"context"
	"errors"
	"time"
)

const (
	AIWebhookSourceRuntime = "ai_runtime"

	AIWebhookStatusProcessing = "processing"
	AIWebhookStatusProcessed  = "processed"
	AIWebhookStatusFailed     = "failed"

	TopicAIResponseReceived = "ai.response.received"
)

var (
	ErrAIWebhookInvalid      = errors.New("invalid ai webhook")
	ErrAIWebhookUnauthorized = errors.New("unauthorized ai webhook")
	ErrAIWebhookConflict     = errors.New("ai webhook event conflict")
	ErrAIWebhookNotFound     = errors.New("ai webhook event not found")
)

type AIWebhookAcceptInput struct {
	Body              []byte
	SignatureHeader   string
	TimestampHeader   string
	EventIDHeader     string
	SignatureVerified bool
}

type AIWebhookReceiveResult struct {
	Status    string         `json:"status"`
	Reason    string         `json:"reason,omitempty"`
	EventID   string         `json:"event_id,omitempty"`
	EventType string         `json:"event_type,omitempty"`
	TenantID  string         `json:"tenant_id,omitempty"`
	Duplicate bool           `json:"duplicate,omitempty"`
	Acquired  bool           `json:"acquired,omitempty"`
	Event     AIWebhookEvent `json:"-"`
}

type AIWebhookRecord struct {
	ID              string         `json:"id"`
	Source          string         `json:"source"`
	EventID         string         `json:"event_id"`
	EventType       string         `json:"event_type"`
	EventVersion    string         `json:"event_version,omitempty"`
	TenantID        string         `json:"tenant_id"`
	StreamID        string         `json:"stream_id,omitempty"`
	AISessionID     string         `json:"ai_session_id,omitempty"`
	AIJobID         string         `json:"ai_job_id,omitempty"`
	RequestID       string         `json:"request_id,omitempty"`
	SignatureValid  bool           `json:"signature_valid"`
	SignatureHeader string         `json:"signature_header,omitempty"`
	TimestampHeader string         `json:"timestamp_header,omitempty"`
	PayloadHash     string         `json:"payload_hash"`
	RawPayload      map[string]any `json:"raw_payload,omitempty"`
	Status          string         `json:"status"`
	AttemptCount    int            `json:"attempt_count"`
	LockedUntil     *time.Time     `json:"locked_until,omitempty"`
	ReceivedAt      time.Time      `json:"received_at"`
	ProcessedAt     *time.Time     `json:"processed_at,omitempty"`
	FailedAt        *time.Time     `json:"failed_at,omitempty"`
	ErrorMessage    string         `json:"error_message,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

type AIWebhookClaim struct {
	Record    *AIWebhookRecord
	Acquired  bool
	Duplicate bool
	Conflict  bool
}

type AIResponseRecord struct {
	ID          string         `json:"id"`
	TenantID    string         `json:"tenant_id"`
	RequestID   string         `json:"request_id,omitempty"`
	AIJobID     string         `json:"ai_job_id,omitempty"`
	AISessionID string         `json:"ai_session_id,omitempty"`
	StreamID    string         `json:"stream_id,omitempty"`
	EventID     string         `json:"event_id"`
	EventType   string         `json:"event_type"`
	Payload     map[string]any `json:"payload,omitempty"`
	ReceivedAt  time.Time      `json:"received_at"`
}

type AIWebhookRepository interface {
	ClaimWebhookEvent(ctx context.Context, record *AIWebhookRecord, lockUntil time.Time) (*AIWebhookClaim, error)
	StoreAIResponse(ctx context.Context, record *AIResponseRecord) error
	ApplyAIResponseToRequest(ctx context.Context, record *AIResponseRecord) error
	MarkWebhookEventProcessed(ctx context.Context, source, eventID string, processedAt time.Time) error
	MarkWebhookEventFailed(ctx context.Context, source, eventID, errorMessage string, failedAt time.Time) error
}

type AIWebhookReceiver interface {
	Accept(ctx context.Context, input AIWebhookAcceptInput) (*AIWebhookReceiveResult, error)
	Process(ctx context.Context, event AIWebhookEvent) error
}
