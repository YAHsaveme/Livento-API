package domain

import (
	"context"
	"errors"
	"time"
)

const (
	CommentPublishPending    = "pending"
	CommentPublishPublishing = "publishing"
	CommentPublishPublished  = "published"
	CommentPublishFailed     = "failed"
)

var (
	ErrCommentSessionNotFound     = errors.New("comment stream session not found")
	ErrCommentBindingMismatch     = errors.New("comment platform binding does not match stream session")
	ErrCommentInboxNotFound       = errors.New("comment inbox record not found")
	ErrCommentIdempotencyConflict = errors.New("external comment identity was reused with different content")
	ErrCommentPublishClaimLost    = errors.New("comment publish claim is no longer active")
)

type CommentInboxRecord struct {
	ID               string
	DedupeKey        string
	ContentHash      string
	RawEventID       string
	PublishStatus    string
	PublishAttempts  int
	PublishedAt      *time.Time
	CanonicalMessage NormalizedChatMessage
}

type CommentPublishClaim struct {
	TenantID   string
	ClaimToken string
	Record     CommentInboxRecord
}

type CommentInboxRepository interface {
	// StoreCanonical validates tenant/session/platform/account binding and
	// inserts the canonical inbox record in one database transaction.
	StoreCanonical(ctx context.Context, message NormalizedChatMessage) (*CommentInboxRecord, bool, error)
	ClaimForPublish(ctx context.Context, tenantID, inboxID string, leaseUntil time.Time) (claimToken string, claimed bool, err error)
	MarkPublished(ctx context.Context, tenantID, inboxID, claimToken, rawEventID string, publishedAt time.Time) error
	MarkPublishFailed(ctx context.Context, tenantID, inboxID, claimToken, reason string, failedAt time.Time) error
}

// CommentInboxDispatchRepository is the cross-tenant operational view used only
// by the trusted background dispatcher. Every returned claim carries its owning
// tenant and every state mutation remains scoped by tenant, inbox ID, and lease
// claim token.
type CommentInboxDispatchRepository interface {
	ClaimPublishBatch(
		ctx context.Context,
		batchSize,
		maxAttempts int,
		retryBefore,
		leaseUntil time.Time,
	) ([]CommentPublishClaim, error)
	MarkPublished(ctx context.Context, tenantID, inboxID, claimToken, rawEventID string, publishedAt time.Time) error
	MarkPublishFailed(ctx context.Context, tenantID, inboxID, claimToken, reason string, failedAt time.Time) error
}

type DurableCommentInboxRepository interface {
	CommentInboxRepository
	CommentInboxDispatchRepository
}
