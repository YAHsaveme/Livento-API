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
	// AIRequestStatusNonDeliverable is the audited terminal state of a
	// bounded retry exhaustion. It is distinct from failed so an exhausted
	// identity is not retried like a transient transport failure.
	AIRequestStatusNonDeliverable AIRequestStatus = "non_deliverable"
)

var (
	ErrAIRequestNotFound   = errors.New("ai request not found")
	ErrIdempotencyConflict = errors.New("idempotency key was reused with a different payload")
	// ErrAIRequestStaleClaim reports that the worker no longer owns the
	// claim it tried to complete: a newer attempt or outcome already won.
	// A stale worker must not overwrite it.
	ErrAIRequestStaleClaim = errors.New("ai request claim is no longer owned by this worker")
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
	// Status overrides the terminal status, defaulting to failed. It lets a
	// bounded-retry exhaustion record a non_deliverable terminal state that
	// is distinguishable from a plain transport failure.
	Status AIRequestStatus
}

// AIRequestRepository writes are fenced on the claim that produced them.
//
// attemptCount is the attempt number ClaimAIRequest handed back in
// AIRequestClaim.Record.AttemptCount, and it is the claim's lease token: every
// reclaim increments it, so a worker whose lock expired and was taken over
// holds a number the row no longer has. The three writes therefore only apply
// while the caller still owns the claim, and a write from a worker that lost it
// reports ErrAIRequestStaleClaim rather than overwriting the newer claim. An
// attempt count below 1 is not a claim the schema can hold, so it can never
// match a row and is refused as a lost claim.
type AIRequestRepository interface {
	ClaimAIRequest(ctx context.Context, record *AIRequestRecord, lockUntil time.Time) (*AIRequestClaim, error)
	CompleteAIRequest(ctx context.Context, tenantID, idempotencyKey string, attemptCount int, patch AIRequestCompletion) (*AIRequestRecord, error)
	FailAIRequest(ctx context.Context, tenantID, idempotencyKey string, attemptCount int, patch AIRequestFailure) (*AIRequestRecord, error)
	// ReleaseAIRequestClaim clears the claim lock without consuming the
	// stable identity, so a later attempt can still deliver. It is used for
	// retryable outcomes, which must never be closed as done. It drops only
	// the caller's own claim, so a stale worker cannot strip a live lock.
	ReleaseAIRequestClaim(ctx context.Context, tenantID, idempotencyKey string, attemptCount int, releasedAt time.Time) (*AIRequestRecord, error)
}
