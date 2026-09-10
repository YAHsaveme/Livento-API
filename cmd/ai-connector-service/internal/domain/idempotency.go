package domain

import (
	"context"
	"errors"
	"time"
)

type AIRequestStatus string

const (
	AIRequestStatusProcessing AIRequestStatus = "processing"
	AIRequestStatusCompleted  AIRequestStatus = "completed"
	AIRequestStatusFailed     AIRequestStatus = "failed"
	AIRequestStatusSkipped    AIRequestStatus = "skipped"
)

var (
	ErrAIRequestNotFound   = errors.New("ai request not found")
	ErrIdempotencyConflict = errors.New("idempotency key was reused with a different payload")
)

type AIRequestRecord struct {
	ID              string          `json:"id"`
	TenantID        string          `json:"tenant_id"`
	StreamID        string          `json:"stream_id,omitempty"`
	RequestID       string          `json:"request_id"`
	IdempotencyKey  string          `json:"idempotency_key"`
	AISessionID     string          `json:"ai_session_id,omitempty"`
	AIJobID         string          `json:"ai_job_id,omitempty"`
	SourceEventID   string          `json:"source_event_id,omitempty"`
	EventType       string          `json:"event_type,omitempty"`
	Status          AIRequestStatus `json:"status"`
	PayloadHash     string          `json:"payload_hash"`
	RequestPayload  map[string]any  `json:"request_payload,omitempty"`
	ResponsePayload map[string]any  `json:"response_payload,omitempty"`
	ErrorMessage    string          `json:"error_message,omitempty"`
	AttemptCount    int             `json:"attempt_count"`
	LockedUntil     *time.Time      `json:"locked_until,omitempty"`
	CompletedAt     *time.Time      `json:"completed_at,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type AIRequestClaim struct {
	Record    *AIRequestRecord
	Acquired  bool
	Duplicate bool
	Conflict  bool
}

type AIRequestCompletion struct {
	AIJobID         string
	ResponsePayload map[string]any
	CompletedAt     time.Time
}

type AIRequestFailure struct {
	ErrorMessage string
	FailedAt     time.Time
}

type AIRequestRepository interface {
	ClaimAIRequest(ctx context.Context, record *AIRequestRecord, lockUntil time.Time) (*AIRequestClaim, error)
	CompleteAIRequest(ctx context.Context, tenantID, idempotencyKey string, patch AIRequestCompletion) (*AIRequestRecord, error)
	FailAIRequest(ctx context.Context, tenantID, idempotencyKey string, patch AIRequestFailure) (*AIRequestRecord, error)
}
