package usecase

import (
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestParseGenerationCompletedEventBuildsArtifactsFromRuntimeResult(t *testing.T) {
	duration := float64(12000)
	event := domain.AIWebhookEvent{
		EventID:   "evt-done-1",
		EventType: domain.AIEventGenerationCompleted,
		TenantID:  "tenant-1",
		RequestID: "req-1",
		AIJobID:   "ai-job-1",
		Payload: map[string]any{
			"result": map[string]any{
				"video_url":     "https://cdn.example.com/tenant-1/jobs/ai-job-1/final.mp4",
				"audio_url":     "https://cdn.example.com/tenant-1/jobs/ai-job-1/audio.wav",
				"thumbnail_url": "https://cdn.example.com/tenant-1/jobs/ai-job-1/thumb.png",
				"duration_ms":   duration,
			},
			"usage": map[string]any{
				"input_tokens":  500,
				"output_tokens": 300,
			},
		},
	}

	payload, err := parseGenerationCompletedEvent(event)
	if err != nil {
		t.Fatalf("parseGenerationCompletedEvent() error = %v", err)
	}
	if payload.TotalArtifacts != 3 || len(payload.Artifacts) != 3 {
		t.Fatalf("artifacts = %d/%d, want 3/3", payload.TotalArtifacts, len(payload.Artifacts))
	}
	if payload.Artifacts[0].Type != domain.ArtifactTypeVideo || payload.Artifacts[0].Format != "mp4" {
		t.Fatalf("video artifact = %#v", payload.Artifacts[0])
	}
	if payload.Artifacts[1].Type != domain.ArtifactTypeAudio || payload.Artifacts[1].Format != "wav" {
		t.Fatalf("audio artifact = %#v", payload.Artifacts[1])
	}
	if payload.Artifacts[2].Type != domain.ArtifactTypeThumbnail || payload.Artifacts[2].Format != "png" {
		t.Fatalf("thumbnail artifact = %#v", payload.Artifacts[2])
	}
	if payload.Artifacts[0].StorageKey != "tenant-1/jobs/ai-job-1/final.mp4" {
		t.Fatalf("storage key = %q", payload.Artifacts[0].StorageKey)
	}
}

func TestParseArtifactReadyEventReadsNestedFramePayload(t *testing.T) {
	event := domain.AIWebhookEvent{
		EventID:   "evt-frame-1",
		EventType: domain.AIEventFrameReady,
		TenantID:  "tenant-1",
		RequestID: "req-1",
		AIJobID:   "ai-job-1",
		Payload: map[string]any{
			"frame": map[string]any{
				"frame_index":  12,
				"timestamp_ms": 500,
				"url":          "https://cdn.example.com/tenant-1/jobs/ai-job-1/frames/000012.png",
				"width":        1280,
				"height":       720,
				"format":       "png",
			},
		},
	}

	payload, err := parseArtifactReadyEvent(event)
	if err != nil {
		t.Fatalf("parseArtifactReadyEvent() error = %v", err)
	}
	if payload.Type != domain.ArtifactTypeFrame {
		t.Fatalf("type = %s, want frame", payload.Type)
	}
	if payload.FrameIndex == nil || *payload.FrameIndex != 12 {
		t.Fatalf("frame index = %#v, want 12", payload.FrameIndex)
	}
	if payload.Metadata["width"] == nil || payload.Metadata["height"] == nil {
		t.Fatalf("metadata = %#v, want width/height copied", payload.Metadata)
	}
}
