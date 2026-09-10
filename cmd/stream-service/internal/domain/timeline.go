package domain

import (
	"context"
	"time"
)

// TrackType identifies the type of media track on the timeline.
type TrackType string

const (
	TrackTypeVideo TrackType = "video"
	TrackTypeAudio TrackType = "audio"
	TrackTypeFrame TrackType = "frame"
	TrackTypeImage TrackType = "image"
)

// TrackPurpose describes how a player should use a timeline track.
type TrackPurpose string

const (
	TrackPurposeProgram    TrackPurpose = "program"
	TrackPurposeBackground TrackPurpose = "background"
	TrackPurposeOverlay    TrackPurpose = "overlay"
	TrackPurposeVoice      TrackPurpose = "voice"
	TrackPurposeMusic      TrackPurpose = "music"
	TrackPurposeFrames     TrackPurpose = "frames"
	TrackPurposeImage      TrackPurpose = "image"
)

// TimelineBuildStatus tells clients whether the timeline is complete enough to
// start playback or only suitable for preview/fallback rendering.
type TimelineBuildStatus string

const (
	TimelineStatusEmpty   TimelineBuildStatus = "empty"
	TimelineStatusReady   TimelineBuildStatus = "ready"
	TimelineStatusPartial TimelineBuildStatus = "partial"
)

// TimelineSegment represents a discrete media clip scheduled on the timeline.
type TimelineSegment struct {
	ID               string                 `json:"id"`                 // Unique ID for this segment
	AttachmentID     string                 `json:"attachment_id"`      // Link back to SessionAssetAttachment
	ArtifactID       string                 `json:"artifact_id"`        // Link back to GenerationArtifact
	ArtifactType     ArtifactType           `json:"artifact_type"`      // Source artifact media type
	JobID            string                 `json:"job_id,omitempty"`   // Generation job that produced this segment
	Role             SessionAssetRole       `json:"role"`               // Role of the asset
	URL              string                 `json:"url"`                // S3/CDN link to the media file
	Format           string                 `json:"format,omitempty"`   // Source container/encoding format
	StartMS          int                    `json:"start_ms"`           // Offset from the beginning of the timeline
	EndMS            int                    `json:"end_ms,omitempty"`   // StartMS + DurationMS for finite segments
	DurationMS       int                    `json:"duration_ms"`        // Playback duration in milliseconds
	SourceDurationMS int                    `json:"source_duration_ms"` // Raw media duration before trimming/looping
	Loop             bool                   `json:"loop"`               // If true, loops indefinitely (typically for background/idle)
	Volume           float64                `json:"volume,omitempty"`   // Playback volume (for audio)
	ZIndex           int                    `json:"z_index"`            // Layering priority (higher is on top, for video)
	TrackID          string                 `json:"track_id,omitempty"`
	FrameIndex       *int                   `json:"frame_index,omitempty"`
	TimestampMS      *int                   `json:"timestamp_ms,omitempty"`
	FrameRate        float64                `json:"frame_rate,omitempty"`
	SyncGroupID      string                 `json:"sync_group_id,omitempty"`
	Voice            *VoiceTimelineMetadata `json:"voice,omitempty"`
	Audio            *AudioTimelineMetadata `json:"audio,omitempty"`
	Video            *VideoTimelineMetadata `json:"video,omitempty"`
	Metadata         map[string]any         `json:"metadata,omitempty"`
}

// TimelineTrack groups a set of non-overlapping (or layered) segments of the same media type.
type TimelineTrack struct {
	ID       string            `json:"id,omitempty"`
	Type     TrackType         `json:"type"`
	Purpose  TrackPurpose      `json:"purpose,omitempty"`
	ZIndex   int               `json:"z_index,omitempty"`
	Segments []TimelineSegment `json:"segments"`
}

// SpeechTiming carries optional word/phoneme timing metadata from a TTS or
// lip-sync provider.
type SpeechTiming struct {
	Text       string  `json:"text,omitempty"`
	StartMS    int     `json:"start_ms"`
	EndMS      int     `json:"end_ms,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
}

// VoiceTimelineMetadata captures voice-specific playback metadata used for
// lip-sync, captions and audio/video alignment.
type VoiceTimelineMetadata struct {
	VoiceID        string         `json:"voice_id,omitempty"`
	Provider       string         `json:"provider,omitempty"`
	Language       string         `json:"language,omitempty"`
	SpeakerID      string         `json:"speaker_id,omitempty"`
	Transcript     string         `json:"transcript,omitempty"`
	WordTimings    []SpeechTiming `json:"word_timings,omitempty"`
	PhonemeTimings []SpeechTiming `json:"phoneme_timings,omitempty"`
}

// AudioTimelineMetadata captures audio-specific technical metadata.
type AudioTimelineMetadata struct {
	Codec        string  `json:"codec,omitempty"`
	SampleRateHz int     `json:"sample_rate_hz,omitempty"`
	Channels     int     `json:"channels,omitempty"`
	BitrateKbps  int     `json:"bitrate_kbps,omitempty"`
	LoudnessLUFS float64 `json:"loudness_lufs,omitempty"`
	DurationMS   int     `json:"duration_ms,omitempty"`
	IsBackground bool    `json:"is_background,omitempty"`
}

// VideoTimelineMetadata captures video/frame-specific technical metadata.
type VideoTimelineMetadata struct {
	Codec       string  `json:"codec,omitempty"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	Resolution  string  `json:"resolution,omitempty"`
	FrameRate   float64 `json:"frame_rate,omitempty"`
	FrameCount  int     `json:"frame_count,omitempty"`
	BitrateKbps int     `json:"bitrate_kbps,omitempty"`
	DurationMS  int     `json:"duration_ms,omitempty"`
}

// PlaybackTimeline represents the complete, unified timeline script for a live session.
type PlaybackTimeline struct {
	SessionID   string              `json:"session_id"`
	BaseTimeMS  int64               `json:"base_time_ms"` // Unix timestamp (ms) when the stream effectively started
	DurationMS  int                 `json:"duration_ms,omitempty"`
	Status      TimelineBuildStatus `json:"status"`
	Tracks      []TimelineTrack     `json:"tracks"`
	Warnings    []string            `json:"warnings,omitempty"`
	Stats       TimelineStats       `json:"stats,omitempty"`
	GeneratedAt time.Time           `json:"generated_at"`
	Version     int                 `json:"version"` // Monotonically increasing version for optimistic locking
}

// TimelineStats gives operators and workers a quick health summary.
type TimelineStats struct {
	AttachmentCount int `json:"attachment_count"`
	SegmentCount    int `json:"segment_count"`
	FrameCount      int `json:"frame_count"`
	AudioDurationMS int `json:"audio_duration_ms,omitempty"`
	VideoDurationMS int `json:"video_duration_ms,omitempty"`
}

// ActiveTimelineSegment is the resolved playback state for one active segment.
type ActiveTimelineSegment struct {
	TrackID      string                 `json:"track_id"`
	TrackType    TrackType              `json:"track_type"`
	TrackPurpose TrackPurpose           `json:"track_purpose,omitempty"`
	SegmentID    string                 `json:"segment_id"`
	AttachmentID string                 `json:"attachment_id"`
	ArtifactID   string                 `json:"artifact_id,omitempty"`
	ArtifactType ArtifactType           `json:"artifact_type,omitempty"`
	JobID        string                 `json:"job_id,omitempty"`
	Role         SessionAssetRole       `json:"role"`
	URL          string                 `json:"url"`
	Format       string                 `json:"format,omitempty"`
	StartMS      int                    `json:"start_ms"`
	EndMS        int                    `json:"end_ms,omitempty"`
	DurationMS   int                    `json:"duration_ms"`
	PositionMS   int                    `json:"position_ms"`
	Loop         bool                   `json:"loop"`
	Volume       float64                `json:"volume,omitempty"`
	ZIndex       int                    `json:"z_index"`
	FrameIndex   *int                   `json:"frame_index,omitempty"`
	TimestampMS  *int                   `json:"timestamp_ms,omitempty"`
	FrameRate    float64                `json:"frame_rate,omitempty"`
	SyncGroupID  string                 `json:"sync_group_id,omitempty"`
	Voice        *VoiceTimelineMetadata `json:"voice,omitempty"`
	Audio        *AudioTimelineMetadata `json:"audio,omitempty"`
	Video        *VideoTimelineMetadata `json:"video,omitempty"`
	Metadata     map[string]any         `json:"metadata,omitempty"`
}

// PlaybackSnapshot is a player-friendly view of the timeline at one point in time.
type PlaybackSnapshot struct {
	SessionID       string                  `json:"session_id"`
	TimelineVersion int                     `json:"timeline_version"`
	ElapsedMS       int                     `json:"elapsed_ms"`
	ActiveSegments  []ActiveTimelineSegment `json:"active_segments"`
	NextEventInMS   int                     `json:"next_event_in_ms,omitempty"`
	Ended           bool                    `json:"ended"`
}

// TimelineManager defines the usecase for rebuilding and fetching session timelines.
type TimelineManager interface {
	// BuildTimeline re-calculates the timeline based on all active SessionAssetAttachments for the given session.
	BuildTimeline(ctx context.Context, tenantID, sessionID string) (*PlaybackTimeline, error)

	// GetTimeline fetches the currently cached/built timeline for the session.
	GetTimeline(ctx context.Context, tenantID, sessionID string) (*PlaybackTimeline, error)
}
