package domain

import (
	"context"
	"errors"
	"time"
)

// BYOK avatar: a workspace's own avatar-provider account. The provider API key is never part of any type that is
// serialized to a client; AvatarConnectionSecret exists only between the repository and the sealer.

var (
	ErrAvatarConnectionNotFound    = errors.New("avatar connection not found")
	ErrAvatarConnectionLimit       = errors.New("avatar connection limit reached")
	ErrAvatarConnectionUnavailable = errors.New("avatar connection unavailable")
	ErrBYOKAvatarNotFound          = errors.New("custom avatar not found")
	ErrBYOKAvatarDuplicate         = errors.New("custom avatar already registered")
	ErrBYOKAvatarInUse             = errors.New("custom avatar is in use")
	ErrBYOKProviderUnavailable     = errors.New("avatar provider check unavailable")
	// ErrAvatarPlanRequired: BYOK avatar is for workspaces on a paid plan (active, unexpired, amount_vnd > 0).
	ErrAvatarPlanRequired = errors.New("avatar plan required")
	ErrBYOKRateLimited    = errors.New("avatar connection rate limited")
)

const (
	AvatarProviderLemonSlice = "lemonslice"
	AvatarProviderSimli      = "simli"
	AvatarProviderBitHuman   = "bithuman"

	// Wave 2 (UNVERIFIED against the real services; enabled only via LIVENTO_BYOK_PROVIDERS).
	AvatarProviderBeyondPresence = "beyondpresence"
	AvatarProviderTavus          = "tavus"
	AvatarProviderAnam           = "anam"
	AvatarProviderRunway         = "runway"

	AvatarConnectionUnverified = "unverified"
	AvatarConnectionValid      = "valid"
	AvatarConnectionInvalid    = "invalid"
	AvatarConnectionRevoked    = "revoked"
)

// AvatarConnection is the client-safe projection (no secret, no ciphertext, no tenant id).
type AvatarConnection struct {
	ID            string     `json:"id"`
	Provider      string     `json:"provider"`
	Label         string     `json:"label"`
	SecretHint    string     `json:"secret_hint"`
	Status        string     `json:"status"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastCheckCode *string    `json:"last_check_code"`
	CreatedAt     time.Time  `json:"created_at"`
}

// AvatarConnectionSecret is a live connection together with its stored ciphertext. Never serialized.
type AvatarConnectionSecret struct {
	AvatarConnection
	TenantID   string
	Ciphertext []byte
	KeyID      string
}

// ByokAvatar is a workspace's own catalog avatar that uses one of its connections.
type ByokAvatar struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Gender      string `json:"gender"`
	Language    string `json:"language"`
	Provider    string `json:"provider"`
	AvatarID    string `json:"avatar_id"`
	// AvatarParams is the provider-specific extra identifiers (never a secret); always an object, {} when none.
	AvatarParams      map[string]string `json:"avatar_params"`
	ConnectionID      string            `json:"connection_id"`
	ThumbnailURL      string            `json:"thumbnail_url,omitempty"`
	SuggestedVoiceID  string            `json:"suggested_voice_id,omitempty"`
	SampleLine        string            `json:"sample_line"`
	Status            string            `json:"status"`
	Available         bool              `json:"available"`
	UnavailableReason string            `json:"unavailable_reason,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
}

type NewByokAvatar struct {
	ConnectionID, AvatarID, DisplayName, Gender, Language string
	ThumbnailURL, SuggestedVoiceID, SampleLine            string
	AvatarParams                                          map[string]string
}

// ByokAvatarPatch: nil fields are unchanged.
type ByokAvatarPatch struct {
	DisplayName, Gender, ThumbnailURL, SuggestedVoiceID, SampleLine, AvatarID, ConnectionID *string
	// AvatarParams non-nil replaces the whole object ({} clears it).
	AvatarParams map[string]string
}

// AvatarConnectionRepository stores connections and the workspace's custom avatars. Every method filters by tenant_id,
// and every write records the tenant audit event in the same transaction (no secret in it).
type AvatarConnectionRepository interface {
	ListAvatarConnections(ctx context.Context, tenantID string) ([]*AvatarConnection, error)
	// CreateAvatarConnection returns ErrAvatarConnectionLimit when the tenant already has 5 live connections.
	CreateAvatarConnection(ctx context.Context, tenantID, actorID string, conn *AvatarConnection, ciphertext []byte, keyID string) error
	// GetAvatarConnection is the client-safe read (no secret) of a LIVE connection, else ErrAvatarConnectionNotFound.
	GetAvatarConnection(ctx context.Context, tenantID, connectionID string) (*AvatarConnection, error)
	// GetAvatarConnectionSecret returns a LIVE (not deleted) connection of the tenant, else ErrAvatarConnectionNotFound.
	GetAvatarConnectionSecret(ctx context.Context, tenantID, connectionID string) (*AvatarConnectionSecret, error)
	// RecordAvatarConnectionCheck stores the result; status "" leaves the status unchanged.
	RecordAvatarConnectionCheck(ctx context.Context, tenantID, actorID, connectionID, status, code string) (time.Time, error)
	// DeleteAvatarConnection soft-deletes, wipes the ciphertext and hides the avatars that use it; returns how many.
	DeleteAvatarConnection(ctx context.Context, tenantID, actorID, connectionID string) (int, error)

	ListByokAvatars(ctx context.Context, tenantID string) ([]*ByokAvatar, error)
	CreateByokAvatar(ctx context.Context, tenantID, actorID string, avatar NewByokAvatar) (*ByokAvatar, error)
	UpdateByokAvatar(ctx context.Context, tenantID, actorID, avatarID string, patch ByokAvatarPatch) (*ByokAvatar, error)
	RetireByokAvatar(ctx context.Context, tenantID, actorID, avatarID string) error
}
