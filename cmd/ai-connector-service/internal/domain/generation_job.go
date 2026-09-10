package domain

import (
	"context"
	"errors"
	"time"
)

// ──────────────────────────────────────────────────────────────────────────────
// Status constants
// ──────────────────────────────────────────────────────────────────────────────

// GenerationJobStatus represents the lifecycle state of an AI generation job.
type GenerationJobStatus string

const (
	JobStatusQueued     GenerationJobStatus = "queued"
	JobStatusProcessing GenerationJobStatus = "processing"
	JobStatusCompleted  GenerationJobStatus = "completed"
	JobStatusFailed     GenerationJobStatus = "failed"
	JobStatusCancelled  GenerationJobStatus = "cancelled"
)

// Valid returns true for known status values.
func (s GenerationJobStatus) Valid() bool {
	switch s {
	case JobStatusQueued, JobStatusProcessing, JobStatusCompleted,
		JobStatusFailed, JobStatusCancelled:
		return true
	default:
		return false
	}
}

// Terminal returns true when no further transitions are possible.
func (s GenerationJobStatus) Terminal() bool {
	return s == JobStatusCompleted || s == JobStatusFailed || s == JobStatusCancelled
}

// ──────────────────────────────────────────────────────────────────────────────
// Domain errors
// ──────────────────────────────────────────────────────────────────────────────

var (
	ErrJobNotFound           = errors.New("generation job not found")
	ErrJobAlreadyExists      = errors.New("generation job already exists (duplicate idempotency key)")
	ErrJobTerminal           = errors.New("generation job is in a terminal state")
	ErrGenerationUnavailable = errors.New("generation capability is unavailable")
	ErrValidation            = errors.New("validation error")
)

// ──────────────────────────────────────────────────────────────────────────────
// GenerationArtifact — an asset produced by the AI runtime
// ──────────────────────────────────────────────────────────────────────────────

// ArtifactType classifies what kind of media an artifact contains.
type ArtifactType string

const (
	ArtifactTypeText      ArtifactType = "text"
	ArtifactTypeAudio     ArtifactType = "audio"
	ArtifactTypeFrame     ArtifactType = "frame"
	ArtifactTypeImage     ArtifactType = "image"
	ArtifactTypeVideo     ArtifactType = "video"
	ArtifactTypeThumbnail ArtifactType = "thumbnail"
)

// Valid returns true for known artifact types.
func (t ArtifactType) Valid() bool {
	switch t {
	case ArtifactTypeText, ArtifactTypeAudio, ArtifactTypeFrame,
		ArtifactTypeImage, ArtifactTypeVideo, ArtifactTypeThumbnail:
		return true
	default:
		return false
	}
}

// GenerationArtifact is a single output asset from an AI generation job.
type GenerationArtifact struct {
	ID             string         `json:"id"`
	TenantID       string         `json:"tenant_id"`
	JobID          string         `json:"job_id"`
	Type           ArtifactType   `json:"type"`
	StorageKey     string         `json:"storage_key"`
	URL            string         `json:"url"`
	Format         string         `json:"format,omitempty"`
	DurationMS     *int           `json:"duration_ms,omitempty"`
	FrameIndex     *int           `json:"frame_index,omitempty"`
	TimestampMS    *int           `json:"timestamp_ms,omitempty"`
	ChecksumSHA256 string         `json:"checksum_sha256,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
}

// ──────────────────────────────────────────────────────────────────────────────
// GenerationJob — orchestration record
// ──────────────────────────────────────────────────────────────────────────────

// GenerationInputType identifies the kind of input fed to the AI.
type GenerationInputType string

const (
	InputTypeScript GenerationInputType = "script"
)

// SceneBreakdown describes a single scene within a script.
type SceneBreakdown struct {
	SceneIndex int    `json:"scene_index"`
	Text       string `json:"text"`
	DurationMS int    `json:"duration_ms"`
}

// GenerationInput is the payload the customer submits as AI input.
type GenerationInput struct {
	Type           GenerationInputType `json:"type"`
	Language       string              `json:"language"`
	Script         string              `json:"script"`
	SceneBreakdown []SceneBreakdown    `json:"scene_breakdown,omitempty"`
}

// AudioOutputConfig holds audio-specific generation settings.
type AudioOutputConfig struct {
	BackgroundMusic bool `json:"background_music"`
	VolumeLevel     int  `json:"volume_level"` // 0–100
}

// OutputConfig controls which artifact types the AI runtime should produce.
type OutputConfig struct {
	Text   bool `json:"text"`
	Audio  bool `json:"audio"`
	Images bool `json:"images"`
	Video  bool `json:"video"`
	Frames bool `json:"frames"`
}

// GenerationConfig holds all AI-rendering parameters.
type GenerationConfig struct {
	Persona    string       `json:"persona"`
	VoiceID    string       `json:"voice_id"`
	AvatarID   string       `json:"avatar_id"`
	Output     OutputConfig `json:"output"`
	FrameRate  int          `json:"frame_rate,omitempty"`
	Resolution string       `json:"resolution,omitempty"`
	Format     string       `json:"format,omitempty"`
}

// UploadTarget describes where the AI runtime should push a specific artifact type.
type UploadTarget struct {
	Method      string `json:"method"`        // "PUT" | "POST"
	URL         string `json:"url,omitempty"` // pre-signed URL
	URLTemplate string `json:"url_template,omitempty"`
	ContentType string `json:"content_type,omitempty"`
}

// GenerationJob is the central orchestration record that tracks an AI media
// generation request from submission through to artifact delivery.
type GenerationJob struct {
	ID             string              `json:"id"`
	TenantID       string              `json:"tenant_id"`
	SessionID      string              `json:"session_id,omitempty"`
	AIHostID       string              `json:"ai_host_id,omitempty"`
	ScriptID       string              `json:"script_id,omitempty"`
	IdempotencyKey string              `json:"idempotency_key"`
	Status         GenerationJobStatus `json:"status"`
	// AIJobID is the identifier returned by the upstream AI runtime.
	AIJobID          string                  `json:"ai_job_id,omitempty"`
	CallbackURL      string                  `json:"callback_url,omitempty"`
	Input            GenerationInput         `json:"input"`
	GenerationConfig GenerationConfig        `json:"generation_config"`
	UploadTargets    map[string]UploadTarget `json:"upload_targets,omitempty"`
	Artifacts        []*GenerationArtifact   `json:"artifacts,omitempty"`
	ErrorMessage     string                  `json:"error_message,omitempty"`
	SubmittedAt      *time.Time              `json:"submitted_at,omitempty"`
	CompletedAt      *time.Time              `json:"completed_at,omitempty"`
	Metadata         map[string]any          `json:"metadata,omitempty"`
	CreatedBy        string                  `json:"created_by"`
	CreatedAt        time.Time               `json:"created_at"`
	UpdatedAt        time.Time               `json:"updated_at"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Request / filter types
// ──────────────────────────────────────────────────────────────────────────────

// SubmitJobRequest is the validated payload for creating a new generation job.
type SubmitJobRequest struct {
	IdempotencyKey   string                  `json:"idempotency_key"`
	SessionID        string                  `json:"session_id,omitempty"`
	AIHostID         string                  `json:"ai_host_id,omitempty"`
	ScriptID         string                  `json:"script_id,omitempty"`
	CallbackURL      string                  `json:"callback_url,omitempty"`
	Input            GenerationInput         `json:"input"`
	GenerationConfig GenerationConfig        `json:"generation_config"`
	UploadTargets    map[string]UploadTarget `json:"upload_targets,omitempty"`
}

// ListJobsFilter controls pagination and filtering for job queries.
type ListJobsFilter struct {
	TenantID  string
	SessionID string
	Status    GenerationJobStatus
	Limit     int
	Offset    int
}

// ──────────────────────────────────────────────────────────────────────────────
// Repository interface
// ──────────────────────────────────────────────────────────────────────────────

// GenerationJobRepository abstracts all persistence operations for generation jobs.
type GenerationJobRepository interface {
	CreateJob(ctx context.Context, job *GenerationJob) error
	GetJobByID(ctx context.Context, tenantID, jobID string) (*GenerationJob, error)
	GetJobByIdempotencyKey(ctx context.Context, tenantID, key string) (*GenerationJob, error)
	ListJobs(ctx context.Context, filter ListJobsFilter) ([]*GenerationJob, error)
	UpdateJobStatus(ctx context.Context, tenantID, jobID string, status GenerationJobStatus, patch JobStatusPatch) error

	// Artifact sub-resources
	RegisterArtifact(ctx context.Context, artifact *GenerationArtifact) error
	ListArtifactsByJob(ctx context.Context, tenantID, jobID string) ([]*GenerationArtifact, error)
}

// JobStatusPatch carries optional fields that can be updated during a status
// transition.
type JobStatusPatch struct {
	AIJobID      string
	ErrorMessage string
	SubmittedAt  *time.Time
	CompletedAt  *time.Time
}

// ──────────────────────────────────────────────────────────────────────────────
// Usecase interface
// ──────────────────────────────────────────────────────────────────────────────

// GenerationJobUsecase defines the business operations available to HTTP handlers.
type GenerationJobUsecase interface {
	// SubmitJob validates the request, persists a queued job record, then
	// dispatches to the AI runtime. Idempotent via idempotency_key.
	SubmitJob(ctx context.Context, tenantID, actorID string, req SubmitJobRequest) (*GenerationJob, error)

	// GetJob returns a job and its current artifacts.
	GetJob(ctx context.Context, tenantID, jobID string) (*GenerationJob, error)

	// ListJobs returns paginated jobs matching the filter.
	ListJobs(ctx context.Context, filter ListJobsFilter) ([]*GenerationJob, error)

	// HandleAIWebhookEvent is called when the AI runtime posts a callback event.
	// It updates the job status, registers new artifacts, and notifies
	// the stream-service so it can attach assets to the live session.
	HandleAIWebhookEvent(ctx context.Context, event AIWebhookEvent) error
}
