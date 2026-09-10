package domain

import (
	"context"
	"errors"
	"time"
)

var ErrSessionCommentReadinessNotFound = errors.New("session comment readiness not found")

const (
	CommentSourceProviderAPI = "provider_api"
	CommentSourceCompanion   = "companion"
	CommentSourceUnavailable = "unavailable"

	CommentReadinessReady          = "ready"
	CommentReadinessProvisioning   = "provisioning"
	CommentReadinessDegraded       = "degraded"
	CommentReadinessActionRequired = "action_required"
	CommentReadinessUnavailable    = "unavailable"
)

// SessionCommentReadiness is a tenant-scoped, server-derived view of the
// comment path for one stream session. Provider payloads never supply these
// ownership fields.
type SessionCommentReadiness struct {
	TenantID                 string     `json:"tenant_id"`
	SessionID                string     `json:"session_id"`
	Platform                 string     `json:"platform"`
	AccountConnected         bool       `json:"account_connected"`
	SessionLinked            bool       `json:"session_linked"`
	SourceMode               string     `json:"source_mode"`
	State                    string     `json:"state"`
	ProviderBindingState     string     `json:"provider_binding_state,omitempty"`
	RealtimeCommentsEntitled bool       `json:"realtime_comments_entitled"`
	ActiveCompanionCount     int        `json:"active_companion_count"`
	PendingDeliveryCount     int64      `json:"pending_delivery_count"`
	LastSourceSuccessAt      *time.Time `json:"last_source_success_at,omitempty"`
	LastCommentAt            *time.Time `json:"last_comment_at,omitempty"`
	UpdatedAt                time.Time  `json:"updated_at"`
}

type SessionCommentReadinessRepository interface {
	GetSessionCommentReadiness(ctx context.Context, tenantID, sessionID string, now time.Time) (*SessionCommentReadiness, error)
}
