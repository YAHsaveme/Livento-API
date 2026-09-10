package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrCommentRelayGrantNotFound   = errors.New("comment relay grant not found")
	ErrCommentRelayGrantExpired    = errors.New("comment relay grant expired")
	ErrCommentRelayGrantRevoked    = errors.New("comment relay grant revoked")
	ErrCommentRelaySessionInactive = errors.New("comment relay session is not active")
	ErrCommentRelayGrantLimit      = errors.New("comment relay active grant limit reached")
	ErrCommentRelayRateLimited     = errors.New("comment relay rate limit exceeded")
)

type CommentRelayGrant struct {
	ID            string     `json:"id"`
	TenantID      string     `json:"tenant_id"`
	SessionID     string     `json:"session_id"`
	Label         string     `json:"label"`
	CreatedBy     string     `json:"created_by"`
	ExpiresAt     time.Time  `json:"expires_at"`
	LastSeenAt    *time.Time `json:"last_seen_at,omitempty"`
	LastMessageAt *time.Time `json:"last_message_at,omitempty"`
	MessageCount  int64      `json:"message_count"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	RevokedBy     string     `json:"revoked_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type CreateCommentRelayGrantRequest struct {
	Label            string `json:"label"`
	ExpiresInMinutes int    `json:"expires_in_minutes,omitempty"`
}

type CreatedCommentRelayGrant struct {
	Grant      CommentRelayGrant `json:"grant"`
	Token      string            `json:"token"`
	IngestPath string            `json:"ingest_path"`
}

type CommentRelayMessageRequest struct {
	ExternalMessageID string `json:"external_message_id"`
	UserID            string `json:"user_id,omitempty"`
	UserName          string `json:"user_name,omitempty"`
	Text              string `json:"text"`
	Language          string `json:"language,omitempty"`
	Timestamp         string `json:"timestamp,omitempty"`
	Source            string `json:"source,omitempty"`
}

type ResolvedCommentRelayGrant struct {
	GrantID   string
	TenantID  string
	SessionID string
}

type CommentRelayGrantRepository interface {
	CreateCommentRelayGrant(ctx context.Context, grant CommentRelayGrant, tokenHash string, maxActive int) (*CommentRelayGrant, error)
	ListCommentRelayGrants(ctx context.Context, tenantID, sessionID string) ([]CommentRelayGrant, error)
	RevokeCommentRelayGrant(ctx context.Context, tenantID, sessionID, grantID, actorID string, revokedAt time.Time) error
	ResolveCommentRelayGrant(ctx context.Context, tokenHash string, usedAt time.Time) (*ResolvedCommentRelayGrant, error)
}

type CommentRelayRateLimiter interface {
	Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, error)
}
