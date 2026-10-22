package domain

import (
	"context"
	"time"
)

// Config Statuses
const (
	ConfigStatusDraft    = "draft"
	ConfigStatusApproved = "approved"
	ConfigStatusActive   = "active"
	ConfigStatusArchived = "archived"
)

// AIHost represents the core identity of an AI Host
type AIHost struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// AudioSettings struct for MediaProfile
type AudioSettings struct {
	BackgroundMusic bool `json:"background_music"`
	VolumeLevel     int  `json:"volume_level" validate:"min=0,max=100"`
}

// MediaProfile contains the generation settings for video/audio
type MediaProfile struct {
	StylePreset   string        `json:"style_preset" validate:"required"` // e.g. cinematic, anime
	Resolution    string        `json:"resolution" validate:"required,oneof=1080p 720p 4k"`
	FrameCount    int           `json:"frame_count" validate:"required,min=1,max=1000"`
	VoiceProvider string        `json:"voice_provider" validate:"required"` // e.g. elevenlabs, openai
	VoiceID       string        `json:"voice_id" validate:"required"`
	AudioSettings AudioSettings `json:"audio_settings"`
}

// PromptConfig contains constraints for the script and overall duration
type PromptConfig struct {
	SystemPrompt   string   `json:"system_prompt" validate:"required"`
	MaxDurationSec int      `json:"max_duration_sec" validate:"required,min=5,max=600"`
	BannedKeywords []string `json:"banned_keywords,omitempty"`
}

// AIHostConfig represents a versioned configuration
type AIHostConfig struct {
	ID           string       `json:"id"`
	AIHostID     string       `json:"ai_host_id"`
	TenantID     string       `json:"tenant_id"`
	Version      int          `json:"version"`
	Status       string       `json:"status"` // draft, approved, active, archived
	MediaProfile MediaProfile `json:"media_profile"`
	PromptConfig PromptConfig `json:"prompt_config"`
	// AvatarCatalogID pins a ready-made avatar from the platform catalog; empty means the Runtime's default avatar.
	AvatarCatalogID string    `json:"avatar_catalog_id,omitempty"`
	CreatedBy       string    `json:"created_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// AIHostRepository handles DB operations for AIHosts and configs
type AIHostRepository interface {
	// AI Hosts
	CreateAIHost(ctx context.Context, host *AIHost) error
	GetAIHostByID(ctx context.Context, id string) (*AIHost, error)
	GetAIHostsByTenant(ctx context.Context, tenantID string) ([]*AIHost, error)
	UpdateAIHost(ctx context.Context, host *AIHost) error
	DeleteAIHost(ctx context.Context, id string) error

	// Configs
	CreateConfig(ctx context.Context, config *AIHostConfig) error
	GetConfigByID(ctx context.Context, id string) (*AIHostConfig, error)
	GetConfigsByHostID(ctx context.Context, hostID string) ([]*AIHostConfig, error)
	GetActiveConfig(ctx context.Context, hostID string) (*AIHostConfig, error)
	UpdateConfigStatus(ctx context.Context, id string, newStatus string) error
	ArchiveActiveConfig(ctx context.Context, hostID string) error
	ActivateConfigTransaction(ctx context.Context, hostID, configID string) error
	// AvatarCatalogSelectable reports whether the catalog row is active, visible to the tenant (platform row or its own
	// private row) and within the tenant's plan, and returns the voice the avatar suggests (may be empty).
	AvatarCatalogSelectable(ctx context.Context, tenantID, avatarCatalogID string) (suggestedVoiceID string, ok bool, err error)
}

// AIHostUsecase handles business logic
type AIHostUsecase interface {
	CreateAIHost(ctx context.Context, tenantID, name, description string) (*AIHost, error)
	GetAIHost(ctx context.Context, tenantID, hostID string) (*AIHost, error)
	GetAIHosts(ctx context.Context, tenantID string) ([]*AIHost, error)
	UpdateAIHost(ctx context.Context, tenantID, hostID, name, description string) (*AIHost, error)
	DeleteAIHost(ctx context.Context, tenantID, hostID string) error

	// avatarCatalogID: nil keeps the pin of the host's active configuration, "" clears it, a value pins that avatar.
	CreateConfigVersion(ctx context.Context, tenantID, hostID, createdBy string, mediaProfile MediaProfile, promptConfig PromptConfig, avatarCatalogID *string) (*AIHostConfig, error)
	GetConfigs(ctx context.Context, tenantID, hostID string) ([]*AIHostConfig, error)
	GetActiveConfig(ctx context.Context, tenantID, hostID string) (*AIHostConfig, error)

	ApproveConfig(ctx context.Context, tenantID, hostID, configID string) error
	ActivateConfig(ctx context.Context, tenantID, hostID, configID string) error
}
