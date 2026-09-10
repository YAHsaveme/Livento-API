package usecase

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"net/url"
	"strings"
	"time"
)

func (u *generationJobUsecase) handleGenerationCompleted(ctx context.Context, event domain.AIWebhookEvent) error {
	payload, err := parseGenerationCompletedEvent(event)
	if err != nil {
		return fmt.Errorf("parse generation_completed payload: %w", err)
	}

	job, err := u.findJobByAIJobID(ctx, event.TenantID, event.AIJobID)
	if err != nil {
		return err
	}

	now := time.Now().UTC()

	// Register each artifact from the completion batch.
	for idx, ap := range payload.Artifacts {
		artifactID := stableArtifactID(event, ap.ArtifactID, fmt.Sprintf("completion:%d:%s:%s", idx, ap.Type, ap.URL))
		artifact := &domain.GenerationArtifact{
			ID:             artifactID,
			TenantID:       job.TenantID,
			JobID:          job.ID,
			Type:           ap.Type,
			StorageKey:     deriveStorageKey(event, ap),
			URL:            ap.URL,
			Format:         ap.Format,
			DurationMS:     ap.DurationMS,
			FrameIndex:     ap.FrameIndex,
			TimestampMS:    ap.TimestampMS,
			ChecksumSHA256: ap.ChecksumSHA256,
			Metadata:       cloneMetadata(ap.Metadata),
			CreatedAt:      now,
		}
		if err := u.repo.RegisterArtifact(ctx, artifact); err != nil {
			u.logger.Error("failed to register artifact during completion",
				"artifact_id", artifact.ID, "error", err)
			// Continue processing remaining artifacts.
			continue
		}

		if job.SessionID != "" {
			notification := ArtifactReadyNotification{
				TenantID:       job.TenantID,
				SessionID:      job.SessionID,
				JobID:          job.ID,
				ArtifactID:     artifact.ID,
				Type:           artifact.Type,
				StorageKey:     artifact.StorageKey,
				URL:            artifact.URL,
				Format:         artifact.Format,
				DurationMS:     artifact.DurationMS,
				FrameIndex:     artifact.FrameIndex,
				TimestampMS:    artifact.TimestampMS,
				ChecksumSHA256: artifact.ChecksumSHA256,
				Metadata:       cloneMetadata(artifact.Metadata),
				Role:           ap.Role,
				SortOrder:      copyIntPtr(ap.SortOrder),
				PlaybackConfig: copyPlaybackConfig(ap.PlaybackConfig),
				AutoAttach:     copyBoolPtr(ap.AutoAttach),
			}
			if err := u.streamNotifier.NotifyArtifactReady(ctx, notification); err != nil {
				u.logger.Error("notify stream-service failed during completion",
					"artifact_id", artifact.ID, "error", err)
			}
		}
	}

	// Mark the job as completed.
	return u.repo.UpdateJobStatus(ctx, job.TenantID, job.ID, domain.JobStatusCompleted,
		domain.JobStatusPatch{CompletedAt: &now})
}

func (u *generationJobUsecase) handleGenerationFailed(ctx context.Context, event domain.AIWebhookEvent) error {
	var payload domain.GenerationFailedPayload
	if err := remarshal(event.Payload, &payload); err != nil {
		return fmt.Errorf("parse generation_failed payload: %w", err)
	}

	job, err := u.findJobByAIJobID(ctx, event.TenantID, event.AIJobID)
	if err != nil {
		return err
	}

	u.logger.Error("AI generation failed",
		"job_id", job.ID,
		"error_code", payload.ErrorCode,
		"error_message", payload.ErrorMessage,
		"retryable", payload.Retryable,
	)

	err = u.repo.UpdateJobStatus(ctx, job.TenantID, job.ID, domain.JobStatusFailed,
		domain.JobStatusPatch{ErrorMessage: fmt.Sprintf("[%s] %s", payload.ErrorCode, payload.ErrorMessage)})
	u.budgetGuard.Release(ctx, job.TenantID, job.ID, "ai_generation_failed")
	return err
}

// findJobByAIJobID looks up our internal job record using the AI runtime's job ID.
// It falls back to a session search when no AI job ID is available.
func (u *generationJobUsecase) findJobByAIJobID(ctx context.Context, tenantID, aiJobID string) (*domain.GenerationJob, error) {
	statuses := []domain.GenerationJobStatus{
		domain.JobStatusProcessing,
		domain.JobStatusQueued,
		domain.JobStatusCompleted,
		domain.JobStatusFailed,
	}
	for _, status := range statuses {
		jobs, err := u.repo.ListJobs(ctx, domain.ListJobsFilter{
			TenantID: tenantID,
			Status:   status,
			Limit:    100,
		})
		if err != nil {
			return nil, fmt.Errorf("list jobs for ai_job_id lookup: %w", err)
		}
		for _, j := range jobs {
			if j.AIJobID == aiJobID {
				return j, nil
			}
		}
	}

	return nil, fmt.Errorf("no job found for ai_job_id=%q in tenant=%q", aiJobID, tenantID)
}

func parseArtifactReadyEvent(event domain.AIWebhookEvent) (domain.ArtifactReadyPayload, error) {
	raw := any(event.Payload)
	if event.EventType == domain.AIEventFrameReady {
		if frame, ok := event.Payload["frame"]; ok {
			raw = frame
		}
	} else if artifact, ok := event.Payload["artifact"]; ok {
		raw = artifact
	}

	var payload domain.ArtifactReadyPayload
	if err := remarshal(raw, &payload); err != nil {
		return payload, err
	}
	payload.JobID = firstNonEmpty(payload.JobID, event.AIJobID)
	if payload.Type == "" {
		payload.Type = inferArtifactType(event.EventType, payload.Format, payload.URL)
	}
	if payload.Metadata == nil {
		payload.Metadata = map[string]any{}
	}
	payload.Metadata["source_event_id"] = event.EventID
	payload.Metadata["source_event_type"] = event.EventType
	if event.EventType == domain.AIEventFrameReady {
		payload.Type = domain.ArtifactTypeFrame
		copyNestedNumber(event.Payload, "frame", "width", payload.Metadata)
		copyNestedNumber(event.Payload, "frame", "height", payload.Metadata)
	}
	if payload.StorageKey == "" {
		payload.StorageKey = deriveStorageKey(event, payload)
	}
	return payload, nil
}

func parseGenerationCompletedEvent(event domain.AIWebhookEvent) (domain.GenerationCompletedPayload, error) {
	var payload domain.GenerationCompletedPayload
	if err := remarshal(event.Payload, &payload); err != nil {
		return payload, err
	}
	if len(payload.Artifacts) > 0 {
		for idx := range payload.Artifacts {
			payload.Artifacts[idx] = normalizeCompletedArtifact(event, payload.Artifacts[idx], idx)
		}
		payload.TotalArtifacts = len(payload.Artifacts)
		return payload, nil
	}

	var runtimePayload struct {
		Result struct {
			VideoURL     string `json:"video_url"`
			AudioURL     string `json:"audio_url"`
			ThumbnailURL string `json:"thumbnail_url"`
			DurationMS   *int   `json:"duration_ms"`
		} `json:"result"`
		Usage map[string]any `json:"usage"`
	}
	if err := remarshal(event.Payload, &runtimePayload); err != nil {
		return payload, err
	}

	artifacts := make([]domain.ArtifactReadyPayload, 0, 3)
	if runtimePayload.Result.VideoURL != "" {
		artifacts = append(artifacts, resultArtifact(event, domain.ArtifactTypeVideo, runtimePayload.Result.VideoURL, "mp4", runtimePayload.Result.DurationMS, runtimePayload.Usage))
	}
	if runtimePayload.Result.AudioURL != "" {
		artifacts = append(artifacts, resultArtifact(event, domain.ArtifactTypeAudio, runtimePayload.Result.AudioURL, "", runtimePayload.Result.DurationMS, runtimePayload.Usage))
	}
	if runtimePayload.Result.ThumbnailURL != "" {
		artifacts = append(artifacts, resultArtifact(event, domain.ArtifactTypeThumbnail, runtimePayload.Result.ThumbnailURL, "", nil, runtimePayload.Usage))
	}
	payload.Artifacts = artifacts
	payload.TotalArtifacts = len(artifacts)
	return payload, nil
}

func normalizeCompletedArtifact(event domain.AIWebhookEvent, payload domain.ArtifactReadyPayload, idx int) domain.ArtifactReadyPayload {
	payload.JobID = firstNonEmpty(payload.JobID, event.AIJobID)
	if payload.Type == "" {
		payload.Type = inferArtifactType(event.EventType, payload.Format, payload.URL)
	}
	if payload.Metadata == nil {
		payload.Metadata = map[string]any{}
	}
	payload.Metadata["source_event_id"] = event.EventID
	payload.Metadata["completion_index"] = idx
	if payload.StorageKey == "" {
		payload.StorageKey = deriveStorageKey(event, payload)
	}
	return payload
}

func resultArtifact(
	event domain.AIWebhookEvent,
	artifactType domain.ArtifactType,
	rawURL string,
	format string,
	durationMS *int,
	usage map[string]any,
) domain.ArtifactReadyPayload {
	payload := domain.ArtifactReadyPayload{
		JobID:      event.AIJobID,
		Type:       artifactType,
		URL:        rawURL,
		Format:     firstNonEmpty(format, formatFromURL(rawURL)),
		DurationMS: durationMS,
		Metadata: map[string]any{
			"source_event_id":   event.EventID,
			"source_event_type": event.EventType,
		},
	}
	if len(usage) > 0 {
		payload.Metadata["usage"] = cloneMetadata(usage)
	}
	payload.StorageKey = deriveStorageKey(event, payload)
	return payload
}

func stableArtifactID(event domain.AIWebhookEvent, provided string, qualifier string) string {
	if strings.TrimSpace(provided) != "" {
		return strings.TrimSpace(provided)
	}
	key := strings.Join([]string{
		event.TenantID,
		event.RequestID,
		event.AIJobID,
		event.EventID,
		qualifier,
	}, "\x00")
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(key)).String()
}

func deriveStorageKey(event domain.AIWebhookEvent, payload domain.ArtifactReadyPayload) string {
	if strings.TrimSpace(payload.StorageKey) != "" {
		return strings.TrimSpace(payload.StorageKey)
	}
	if parsed, err := url.Parse(strings.TrimSpace(payload.URL)); err == nil {
		if path := strings.TrimLeft(parsed.Path, "/"); path != "" {
			return path
		}
	}
	return fmt.Sprintf("ai/%s/%s/%s/%s", event.TenantID, firstNonEmpty(event.AIJobID, event.RequestID), event.EventID, payload.Type)
}

func inferArtifactType(eventType string, format string, rawURL string) domain.ArtifactType {
	if eventType == domain.AIEventFrameReady {
		return domain.ArtifactTypeFrame
	}
	value := strings.ToLower(firstNonEmpty(format, formatFromURL(rawURL)))
	switch value {
	case "wav", "mp3", "aac", "flac", "ogg", "m4a":
		return domain.ArtifactTypeAudio
	case "mp4", "mov", "webm", "mkv":
		return domain.ArtifactTypeVideo
	case "jpg", "jpeg", "png", "webp", "gif":
		return domain.ArtifactTypeImage
	default:
		return domain.ArtifactTypeText
	}
}

func formatFromURL(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	path := parsed.Path
	idx := strings.LastIndex(path, ".")
	if idx < 0 || idx == len(path)-1 {
		return ""
	}
	return strings.ToLower(path[idx+1:])
}

func copyNestedNumber(payload map[string]any, objectKey, fieldKey string, metadata map[string]any) {
	if len(payload) == 0 || metadata == nil {
		return
	}
	object, ok := payload[objectKey].(map[string]any)
	if !ok {
		return
	}
	if value, ok := object[fieldKey]; ok {
		metadata[fieldKey] = value
	}
}
