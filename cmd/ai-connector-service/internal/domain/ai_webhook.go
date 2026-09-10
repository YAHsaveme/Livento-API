package domain

import "time"

// ──────────────────────────────────────────────────────────────────────────────
// AI Webhook event types (matches openapi.yaml AIWebhookEvent.event_type enum)
// ──────────────────────────────────────────────────────────────────────────────

const (
	// AIEventArtifactReady is published when a single artifact (audio/frame/video)
	// has been uploaded to its target storage location and is ready to consume.
	AIEventArtifactReady = "ai.artifact.ready"

	// AIEventFrameReady is published for each rendered avatar frame (high-frequency).
	AIEventFrameReady = "ai.frame.ready"

	// AIEventGenerationCompleted is published when the whole generation job finishes
	// successfully and all artifacts are available.
	AIEventGenerationCompleted = "ai.generation.completed"

	// AIEventGenerationFailed is published when a generation job fails permanently.
	AIEventGenerationFailed = "ai.generation.failed"

	// AIEventResponseCompleted is published when a real-time AI response turn ends.
	AIEventResponseCompleted = "ai.response.completed"

	// AIEventResponseFailed is published when a real-time AI response turn fails.
	AIEventResponseFailed = "ai.response.failed"

	// AIEventUsageReported carries token/GPU usage metrics for cost tracking.
	AIEventUsageReported = "ai.usage.reported"
)

// ──────────────────────────────────────────────────────────────────────────────
// Envelope
// ──────────────────────────────────────────────────────────────────────────────

// AIWebhookEvent is the signed envelope the AI runtime POSTs to our callback URL.
// It is validated against the X-AI-Signature header before processing.
type AIWebhookEvent struct {
	EventID      string    `json:"event_id"`
	EventType    string    `json:"event_type"`
	EventVersion string    `json:"event_version"`
	TenantID     string    `json:"tenant_id"`
	StreamID     string    `json:"stream_id,omitempty"`
	AISessionID  string    `json:"ai_session_id,omitempty"`
	AIJobID      string    `json:"ai_job_id,omitempty"`
	RequestID    string    `json:"request_id"`
	Timestamp    time.Time `json:"timestamp"`
	// Payload contains event-specific data. Use the typed helpers below to parse it.
	Payload map[string]any `json:"payload"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Typed payload helpers — avoid raw map[string]any in business logic
// ──────────────────────────────────────────────────────────────────────────────

// ArtifactReadyPayload is parsed from AIWebhookEvent.Payload when
// EventType == AIEventArtifactReady or AIEventFrameReady.
type ArtifactReadyPayload struct {
	JobID          string          `json:"job_id"`
	ArtifactID     string          `json:"artifact_id"`
	Type           ArtifactType    `json:"type"`
	StorageKey     string          `json:"storage_key"`
	URL            string          `json:"url"`
	Format         string          `json:"format,omitempty"`
	DurationMS     *int            `json:"duration_ms,omitempty"`
	FrameIndex     *int            `json:"frame_index,omitempty"`
	TimestampMS    *int            `json:"timestamp_ms,omitempty"`
	ChecksumSHA256 string          `json:"checksum_sha256,omitempty"`
	Metadata       map[string]any  `json:"metadata,omitempty"`
	Role           string          `json:"role,omitempty"`
	SortOrder      *int            `json:"sort_order,omitempty"`
	PlaybackConfig *PlaybackConfig `json:"playback_config,omitempty"`
	AutoAttach     *bool           `json:"auto_attach,omitempty"`
}

// PlaybackConfig carries optional stream-service playback hints from the AI runtime.
type PlaybackConfig struct {
	Loop           bool    `json:"loop,omitempty"`
	Autoplay       bool    `json:"autoplay,omitempty"`
	Volume         float64 `json:"volume,omitempty"`
	StartOffsetMS  int     `json:"start_offset_ms,omitempty"`
	DuckingEnabled bool    `json:"ducking_enabled,omitempty"`
	DuckingLevel   float64 `json:"ducking_level,omitempty"`
	FadeMS         int     `json:"fade_ms,omitempty"`
}

// GenerationCompletedPayload is parsed from AIWebhookEvent.Payload when
// EventType == AIEventGenerationCompleted.
type GenerationCompletedPayload struct {
	JobID          string                 `json:"job_id"`
	TotalArtifacts int                    `json:"total_artifacts"`
	Artifacts      []ArtifactReadyPayload `json:"artifacts"`
}

// GenerationFailedPayload is parsed from AIWebhookEvent.Payload when
// EventType == AIEventGenerationFailed.
type GenerationFailedPayload struct {
	JobID        string `json:"job_id"`
	ErrorCode    string `json:"error_code"`
	ErrorMessage string `json:"error_message"`
	Retryable    bool   `json:"retryable"`
}

// UsageReportedPayload is parsed from AIWebhookEvent.Payload when
// EventType == AIEventUsageReported.
type UsageReportedPayload struct {
	JobID        string `json:"job_id"`
	ModelID      string `json:"model_id"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
	GPUSeconds   int    `json:"gpu_seconds"`
	StorageBytes int64  `json:"storage_bytes"`
}
