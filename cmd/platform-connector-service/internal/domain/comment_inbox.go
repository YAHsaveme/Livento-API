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
	ErrCommentSessionNotFound          = errors.New("comment stream session not found")
	ErrCommentBindingMismatch          = errors.New("comment platform binding does not match stream session")
	ErrCommentInboxNotFound            = errors.New("comment inbox record not found")
	ErrCommentIdempotencyConflict      = errors.New("external comment identity was reused with different content")
	ErrCommentPublishClaimLost         = errors.New("comment publish claim is no longer active")
	ErrFacebookCommentTimestampMissing = errors.New("facebook provider created_time is required")
	ErrFacebookCommentTimestampInvalid = errors.New("facebook provider created_time is invalid")
)

const (
	FacebookCommentQuarantineMissingCreatedTime = "facebook_created_time_missing"
	FacebookCommentQuarantineInvalidCreatedTime = "facebook_created_time_invalid"
	FacebookCommentQuarantineOverLimit          = "facebook_comment_over_limit"
	FacebookCommentQuarantineIdentityConflict   = "facebook_comment_identity_conflict"

	// FacebookCommentQuarantineMessageMaxRunes bounds the message kept for
	// over-limit and identity-conflict evidence (a prefix; not the full text).
	FacebookCommentQuarantineMessageMaxRunes = 256
)

// FacebookCommentIntakeFence scopes a Graph-poll result to the exact lease and
// server-owned Live binding that produced it. It is intentionally internal to
// the adapter boundary; task-002's canonical event payload is unchanged.
type FacebookCommentIntakeFence struct {
	BindingID            string
	ClaimToken           string
	TenantID             string
	SessionID            string
	PlatformConnectionID string
	ExternalAccountID    string
	ExternalLiveID       string
}

// FacebookCommentQuarantine is durable non-delivery evidence for a Graph
// comment that cannot enter canonical intake because its provider timestamp is
// absent or malformed. The source ID and raw timestamp are retained exactly.
type FacebookCommentQuarantine struct {
	SourceCommentID string
	AuthorID        string
	AuthorName      string
	Message         string
	CreatedTimeRaw  string
	Reason          string
}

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

// FacebookCommentInboxRepository adds the collector-only, lease-fenced write
// used by the Facebook polling adapter. Generic callers retain StoreCanonical.
type FacebookCommentInboxRepository interface {
	CommentInboxRepository
	StoreFacebookCanonical(ctx context.Context, message NormalizedChatMessage, fence FacebookCommentIntakeFence) (*CommentInboxRecord, bool, error)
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
