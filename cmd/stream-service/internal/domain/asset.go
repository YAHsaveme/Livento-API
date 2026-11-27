package domain

import (
	"context"
	"errors"
	"time"
)

const (
	EventSessionAssetAttached          = "stream.session.asset.attached"
	EventSessionAssetUpdated           = "stream.session.asset.updated"
	EventSessionAssetDetached          = "stream.session.asset.detached"
	EventSessionAssetAutoAttachSkipped = "stream.session.asset.auto_attach_skipped"
)

type ArtifactType string

const (
	ArtifactTypeText      ArtifactType = "text"
	ArtifactTypeAudio     ArtifactType = "audio"
	ArtifactTypeFrame     ArtifactType = "frame"
	ArtifactTypeImage     ArtifactType = "image"
	ArtifactTypeVideo     ArtifactType = "video"
	ArtifactTypeThumbnail ArtifactType = "thumbnail"
)

type ArtifactStatus string

const (
	ArtifactStatusPending  ArtifactStatus = "pending"
	ArtifactStatusReady    ArtifactStatus = "ready"
	ArtifactStatusFailed   ArtifactStatus = "failed"
	ArtifactStatusArchived ArtifactStatus = "archived"
)

type SessionAssetRole string

const (
	RolePrimaryVideo    SessionAssetRole = "primary_video"
	RoleIntro           SessionAssetRole = "intro"
	RoleOutro           SessionAssetRole = "outro"
	RoleBackground      SessionAssetRole = "background"
	RoleOverlay         SessionAssetRole = "overlay"
	RoleProductShowcase SessionAssetRole = "product_showcase"
	RoleAudioTrack      SessionAssetRole = "audio_track"
	RoleThumbnail       SessionAssetRole = "thumbnail"
)

var (
	ErrArtifactNotFound    = errors.New("generation artifact not found")
	ErrAttachmentNotFound  = errors.New("session asset attachment not found")
	ErrArtifactNotReady    = errors.New("artifact is not ready for attachment")
	ErrDuplicateAttachment = errors.New("artifact is already attached to this session")
	ErrSessionNotEditable  = errors.New("session does not allow asset changes in current status")
	ErrAIArtifactNotStored = errors.New("ai artifact has not been stored by ai orchestrator")
	ErrMediaUploadDisabled = errors.New("studio media uploads are not configured")
	ErrMediaUploadInvalid  = errors.New("studio media upload is invalid")
)

type PlaybackConfig struct {
	Loop           bool    `json:"loop"`
	Autoplay       bool    `json:"autoplay"`
	Volume         float64 `json:"volume,omitempty"`
	StartOffsetMS  int     `json:"start_offset_ms,omitempty"`
	DuckingEnabled bool    `json:"ducking_enabled"`
	DuckingLevel   float64 `json:"ducking_level"`
	FadeMS         int     `json:"fade_ms"`
	// Layout places an overlay/sticker/image asset on the stage; nil keeps the page's default placement. It must stay a
	// pointer: marshalPlaybackConfig compares PlaybackConfig with ==.
	Layout *StageObject `json:"layout,omitempty"`
	// Fit frames a full-frame asset (the background, or an overlay without a layout); nil keeps the page's default
	// (background fills the frame, overlay shows whole, both centred). Pointer for the same reason as Layout.
	Fit *FrameFit `json:"fit,omitempty"`
}

// StageObject is one draggable object on the live canvas. Units are percent of the frame, so the placement is
// independent of the output resolution: X/Y are the centre, W the width, Z the stacking order. Kind is only used by
// assets (overlay, sticker, image) and is empty for the avatar and the order tag.
type StageObject struct {
	Kind        string  `json:"kind,omitempty"`
	XPct        float64 `json:"x_pct"`
	YPct        float64 `json:"y_pct"`
	WPct        float64 `json:"w_pct"`
	RotationDeg float64 `json:"rotation_deg"`
	Z           int     `json:"z"`
	// Crop trims the picture's own edges before it is placed (assets only); nil shows the whole picture. W is then the
	// width of what remains visible. Pointer so StageObject stays comparable with ==.
	Crop *StageCrop `json:"crop,omitempty"`
}

// StageCrop is the percent of the source picture cut from each edge. The non-destructive crop keeps the original
// file; the page hides the trimmed edges.
type StageCrop struct {
	LeftPct   float64 `json:"left_pct"`
	TopPct    float64 `json:"top_pct"`
	RightPct  float64 `json:"right_pct"`
	BottomPct float64 `json:"bottom_pct"`
}

// FrameFit is how a full-frame picture sits in the stage: Mode "cover" fills the frame (edges may be cut), "contain"
// shows the whole picture. Zoom (1-4) enlarges it about the focus point; FocusX/Y (percent of the picture) is the
// point kept in view, which is what panning moves. Like CSS object-fit + object-position + scale, so it holds for any
// canvas format and output resolution. A nil focus coordinate represents an omitted or null value in JSON.
type FrameFit struct {
	Mode      string   `json:"mode"`
	Zoom      float64  `json:"zoom"`
	FocusXPct *float64 `json:"focus_x_pct"`
	FocusYPct *float64 `json:"focus_y_pct"`
}

type GenerationArtifact struct {
	ID             string         `json:"id"`
	TenantID       string         `json:"tenant_id"`
	JobID          string         `json:"job_id,omitempty"`
	Type           ArtifactType   `json:"type"`
	StorageKey     string         `json:"storage_key"`
	URL            string         `json:"url"`
	Format         string         `json:"format,omitempty"`
	DurationMS     *int           `json:"duration_ms,omitempty"`
	FrameIndex     *int           `json:"frame_index,omitempty"`
	TimestampMS    *int           `json:"timestamp_ms,omitempty"`
	ChecksumSHA256 string         `json:"checksum_sha256,omitempty"`
	Status         ArtifactStatus `json:"status"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
}

type SessionAssetAttachment struct {
	ID             string              `json:"id"`
	TenantID       string              `json:"tenant_id"`
	SessionID      string              `json:"session_id"`
	ArtifactID     string              `json:"artifact_id"`
	Role           SessionAssetRole    `json:"role"`
	SortOrder      int                 `json:"sort_order"`
	PlaybackConfig PlaybackConfig      `json:"playback_config"`
	AttachedBy     string              `json:"attached_by,omitempty"`
	AttachedAt     time.Time           `json:"attached_at"`
	Artifact       *GenerationArtifact `json:"artifact,omitempty"`
}

type AttachAssetRequest struct {
	ArtifactID     string           `json:"artifact_id"`
	Role           SessionAssetRole `json:"role"`
	SortOrder      *int             `json:"sort_order,omitempty"`
	PlaybackConfig *PlaybackConfig  `json:"playback_config,omitempty"`
}

type BulkAttachAssetsRequest struct {
	Assets []AttachAssetRequest `json:"assets"`
}

type UpdateSessionAssetRequest struct {
	Role           *SessionAssetRole `json:"role,omitempty"`
	SortOrder      *int              `json:"sort_order,omitempty"`
	PlaybackConfig *PlaybackConfig   `json:"playback_config,omitempty"`
}

type SessionAssetRepository interface {
	CreateArtifact(ctx context.Context, artifact *GenerationArtifact) error
	GetArtifact(ctx context.Context, tenantID, artifactID string) (*GenerationArtifact, error)
	ListLibraryArtifacts(ctx context.Context, tenantID string, limit int) ([]*GenerationArtifact, error)
	CompleteArtifactUpload(ctx context.Context, tenantID, artifactID string, durationMS *int, checksumSHA256 string, metadata map[string]any) (*GenerationArtifact, error)
	GetRecordingArtifactByEgressID(ctx context.Context, tenantID, egressID string) (*GenerationArtifact, error)
	ListArtifactsByJob(ctx context.Context, tenantID, jobID string) ([]*GenerationArtifact, error)

	AttachAsset(ctx context.Context, attachment *SessionAssetAttachment) error
	GetAttachment(ctx context.Context, tenantID, sessionID, attachmentID string) (*SessionAssetAttachment, error)
	ListSessionAssets(ctx context.Context, tenantID, sessionID string) ([]*SessionAssetAttachment, error)
	IsArtifactAttached(ctx context.Context, tenantID, sessionID, artifactID string) (bool, error)
	UpdateAttachment(ctx context.Context, attachment *SessionAssetAttachment) error
	DetachAsset(ctx context.Context, tenantID, sessionID, attachmentID string, detachedAt time.Time) error
}

// AtomicSessionAssetRepository is implemented by production repositories that
// can attach a validated batch while holding the stream-session lifecycle lock.
type AtomicSessionAssetRepository interface {
	AttachAssetsAtomically(ctx context.Context, tenantID, sessionID string, attachments []*SessionAssetAttachment) error
}

// RecordingArtifactLifecycleRepository supports server-side reconciliation of
// LiveKit recordings even when no Studio client is polling the session.
type RecordingArtifactLifecycleRepository interface {
	ListPendingRecordingArtifacts(ctx context.Context, limit int) ([]*GenerationArtifact, error)
	UpdateRecordingArtifactStatus(ctx context.Context, tenantID, artifactID string, status ArtifactStatus, metadata map[string]any) error
}

type CreateStudioMediaUploadRequest struct {
	FileName    string       `json:"file_name"`
	ContentType string       `json:"content_type"`
	SizeBytes   int64        `json:"size_bytes"`
	Type        ArtifactType `json:"type"`
}

type CompleteStudioMediaUploadRequest struct {
	DurationMS     *int   `json:"duration_ms,omitempty"`
	ChecksumSHA256 string `json:"checksum_sha256,omitempty"`
}

type StudioMediaUploadTicket struct {
	ArtifactID string            `json:"artifact_id"`
	UploadURL  string            `json:"upload_url"`
	Headers    map[string]string `json:"headers"`
	ExpiresAt  time.Time         `json:"expires_at"`
}

type StudioMediaUsecase interface {
	CreateUpload(ctx context.Context, tenantID, actorID string, req CreateStudioMediaUploadRequest) (*StudioMediaUploadTicket, error)
	CompleteUpload(ctx context.Context, tenantID, artifactID string, req CompleteStudioMediaUploadRequest) (*GenerationArtifact, error)
	ListLibrary(ctx context.Context, tenantID string, limit int) ([]*GenerationArtifact, error)
}

type SessionAssetUsecase interface {
	GetArtifact(ctx context.Context, tenantID, artifactID string) (*GenerationArtifact, error)
	ListArtifactsByJob(ctx context.Context, tenantID, jobID string) ([]*GenerationArtifact, error)

	AttachAsset(ctx context.Context, tenantID, sessionID, actorID string, req AttachAssetRequest) (*SessionAssetAttachment, error)
	BulkAttachAssets(ctx context.Context, tenantID, sessionID, actorID string, req BulkAttachAssetsRequest) ([]*SessionAssetAttachment, error)
	ListSessionAssets(ctx context.Context, tenantID, sessionID string) ([]*SessionAssetAttachment, error)
	UpdateSessionAsset(ctx context.Context, tenantID, sessionID, attachmentID, actorID string, req UpdateSessionAssetRequest) (*SessionAssetAttachment, error)
	DetachSessionAsset(ctx context.Context, tenantID, sessionID, attachmentID, actorID string) error

	// HandleAIArtifactReady attaches a stored AI artifact to the session.
	// stream-service never calls AI Runtime and never creates AI artifacts directly;
	// generation_artifacts must already be persisted by ai-connector-service.
	HandleAIArtifactReady(ctx context.Context, req AIArtifactReadyPayload) error
}

type AIArtifactReadyPayload struct {
	TenantID       string           `json:"tenant_id"`
	SessionID      string           `json:"session_id"`
	JobID          string           `json:"job_id"`
	ArtifactID     string           `json:"artifact_id"`
	Type           ArtifactType     `json:"type"`
	StorageKey     string           `json:"storage_key"`
	URL            string           `json:"url"`
	Format         string           `json:"format,omitempty"`
	DurationMS     *int             `json:"duration_ms,omitempty"`
	FrameIndex     *int             `json:"frame_index,omitempty"`
	TimestampMS    *int             `json:"timestamp_ms,omitempty"`
	ChecksumSHA256 string           `json:"checksum_sha256,omitempty"`
	Metadata       map[string]any   `json:"metadata,omitempty"`
	Role           SessionAssetRole `json:"role,omitempty"`
	SortOrder      *int             `json:"sort_order,omitempty"`
	PlaybackConfig *PlaybackConfig  `json:"playback_config,omitempty"`
	AutoAttach     *bool            `json:"auto_attach,omitempty"`
}

func (t ArtifactType) Valid() bool {
	switch t {
	case ArtifactTypeText, ArtifactTypeAudio, ArtifactTypeFrame,
		ArtifactTypeImage, ArtifactTypeVideo, ArtifactTypeThumbnail:
		return true
	default:
		return false
	}
}

func (s ArtifactStatus) Valid() bool {
	switch s {
	case ArtifactStatusPending, ArtifactStatusReady, ArtifactStatusFailed, ArtifactStatusArchived:
		return true
	default:
		return false
	}
}

func (r SessionAssetRole) Valid() bool {
	switch r {
	case RolePrimaryVideo, RoleIntro, RoleOutro, RoleBackground,
		RoleOverlay, RoleProductShowcase, RoleAudioTrack, RoleThumbnail:
		return true
	default:
		return false
	}
}

// SessionAllowsAssetChanges returns true when assets can be attached, updated or detached.
func SessionAllowsAssetChanges(status StreamStatus) bool {
	if status.Terminal() {
		return false
	}
	switch status {
	case StatusDraft, StatusScheduled, StatusPreparing, StatusReady,
		StatusLive, StatusPaused:
		return true
	default:
		return false
	}
}
