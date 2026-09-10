package usecase

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func TestAudioPlaybackDefaultsAndValidation(t *testing.T) {
	config := defaultPlaybackConfig(domain.RoleAudioTrack)
	if !config.Autoplay || !config.Loop || !config.DuckingEnabled || config.Volume != 0.75 || config.DuckingLevel != 0.28 || config.FadeMS != 320 {
		t.Fatalf("audio defaults = %#v", config)
	}
	for _, invalid := range []domain.PlaybackConfig{
		{Volume: math.NaN()},
		{Volume: 1.01},
		{StartOffsetMS: -1},
		{DuckingLevel: 1.01},
		{FadeMS: 5001},
	} {
		if err := validatePlaybackConfig(invalid); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("validatePlaybackConfig(%#v) error = %v, want validation", invalid, err)
		}
	}
}

type memoryAssetRepo struct {
	artifacts   map[string]*domain.GenerationArtifact
	attachments map[string]*domain.SessionAssetAttachment
	detached    map[string]bool
}

func newMemoryAssetRepo() *memoryAssetRepo {
	return &memoryAssetRepo{
		artifacts:   make(map[string]*domain.GenerationArtifact),
		attachments: make(map[string]*domain.SessionAssetAttachment),
		detached:    make(map[string]bool),
	}
}

type recordingTimelineManager struct {
	builds int
}

func (m *recordingTimelineManager) BuildTimeline(_ context.Context, _, sessionID string) (*domain.PlaybackTimeline, error) {
	m.builds++
	return &domain.PlaybackTimeline{SessionID: sessionID, Version: m.builds}, nil
}

func (m *recordingTimelineManager) GetTimeline(_ context.Context, _, sessionID string) (*domain.PlaybackTimeline, error) {
	return &domain.PlaybackTimeline{SessionID: sessionID, Version: m.builds}, nil
}

func (r *memoryAssetRepo) GetArtifact(_ context.Context, tenantID, artifactID string) (*domain.GenerationArtifact, error) {
	artifact, ok := r.artifacts[artifactID]
	if !ok || artifact.TenantID != tenantID {
		return nil, domain.ErrArtifactNotFound
	}
	return cloneArtifact(artifact), nil
}

func (r *memoryAssetRepo) CreateArtifact(_ context.Context, artifact *domain.GenerationArtifact) error {
	r.artifacts[artifact.ID] = cloneArtifact(artifact)
	return nil
}

func (r *memoryAssetRepo) ListLibraryArtifacts(_ context.Context, tenantID string, limit int) ([]*domain.GenerationArtifact, error) {
	items := make([]*domain.GenerationArtifact, 0)
	for _, artifact := range r.artifacts {
		if artifact.TenantID == tenantID && artifact.Status == domain.ArtifactStatusReady {
			items = append(items, cloneArtifact(artifact))
			if limit > 0 && len(items) >= limit {
				break
			}
		}
	}
	return items, nil
}

func (r *memoryAssetRepo) CompleteArtifactUpload(_ context.Context, tenantID, artifactID string, durationMS *int, checksum string, metadata map[string]any) (*domain.GenerationArtifact, error) {
	artifact, ok := r.artifacts[artifactID]
	if !ok || artifact.TenantID != tenantID {
		return nil, domain.ErrArtifactNotFound
	}
	artifact.Status = domain.ArtifactStatusReady
	artifact.DurationMS = durationMS
	artifact.ChecksumSHA256 = checksum
	if artifact.Metadata == nil {
		artifact.Metadata = map[string]any{}
	}
	for key, value := range metadata {
		artifact.Metadata[key] = value
	}
	return cloneArtifact(artifact), nil
}

func (r *memoryAssetRepo) GetRecordingArtifactByEgressID(_ context.Context, tenantID, egressID string) (*domain.GenerationArtifact, error) {
	for _, artifact := range r.artifacts {
		if artifact.TenantID == tenantID && artifact.Metadata["source"] == "livekit_recording" && artifact.Metadata["egress_id"] == egressID {
			return cloneArtifact(artifact), nil
		}
	}
	return nil, domain.ErrArtifactNotFound
}

func (r *memoryAssetRepo) ListPendingRecordingArtifacts(_ context.Context, limit int) ([]*domain.GenerationArtifact, error) {
	items := make([]*domain.GenerationArtifact, 0)
	for _, artifact := range r.artifacts {
		if artifact.Status == domain.ArtifactStatusPending && artifact.Metadata["source"] == "livekit_recording" {
			items = append(items, cloneArtifact(artifact))
			if limit > 0 && len(items) >= limit {
				break
			}
		}
	}
	return items, nil
}

func (r *memoryAssetRepo) UpdateRecordingArtifactStatus(_ context.Context, tenantID, artifactID string, status domain.ArtifactStatus, metadata map[string]any) error {
	artifact, ok := r.artifacts[artifactID]
	if !ok || artifact.TenantID != tenantID || artifact.Status != domain.ArtifactStatusPending {
		return domain.ErrArtifactNotFound
	}
	artifact.Status = status
	for key, value := range metadata {
		artifact.Metadata[key] = value
	}
	return nil
}

func (r *memoryAssetRepo) ListArtifactsByJob(_ context.Context, tenantID, jobID string) ([]*domain.GenerationArtifact, error) {
	var artifacts []*domain.GenerationArtifact
	for _, artifact := range r.artifacts {
		if artifact.TenantID == tenantID && artifact.JobID == jobID {
			artifacts = append(artifacts, cloneArtifact(artifact))
		}
	}
	return artifacts, nil
}

func (r *memoryAssetRepo) AttachAsset(_ context.Context, attachment *domain.SessionAssetAttachment) error {
	for id, existing := range r.attachments {
		if r.detached[id] {
			continue
		}
		if existing.SessionID == attachment.SessionID && existing.ArtifactID == attachment.ArtifactID {
			return domain.ErrDuplicateAttachment
		}
	}
	r.attachments[attachment.ID] = cloneAttachment(attachment)
	return nil
}

func (r *memoryAssetRepo) AttachAssetsAtomically(_ context.Context, tenantID, sessionID string, attachments []*domain.SessionAssetAttachment) error {
	seen := make(map[string]bool)
	for id, existing := range r.attachments {
		if !r.detached[id] && existing.TenantID == tenantID && existing.SessionID == sessionID {
			seen[existing.ArtifactID] = true
		}
	}
	for _, attachment := range attachments {
		if attachment == nil || attachment.TenantID != tenantID || attachment.SessionID != sessionID {
			return domain.ErrValidation
		}
		if seen[attachment.ArtifactID] {
			return domain.ErrDuplicateAttachment
		}
		seen[attachment.ArtifactID] = true
	}
	for _, attachment := range attachments {
		r.attachments[attachment.ID] = cloneAttachment(attachment)
	}
	return nil
}

func (r *memoryAssetRepo) GetAttachment(_ context.Context, tenantID, sessionID, attachmentID string) (*domain.SessionAssetAttachment, error) {
	attachment, ok := r.attachments[attachmentID]
	if !ok || attachment.TenantID != tenantID || attachment.SessionID != sessionID || r.detached[attachmentID] {
		return nil, domain.ErrAttachmentNotFound
	}
	out := cloneAttachment(attachment)
	if artifact, ok := r.artifacts[attachment.ArtifactID]; ok {
		out.Artifact = cloneArtifact(artifact)
	}
	return out, nil
}

func (r *memoryAssetRepo) ListSessionAssets(_ context.Context, tenantID, sessionID string) ([]*domain.SessionAssetAttachment, error) {
	var attachments []*domain.SessionAssetAttachment
	for id, attachment := range r.attachments {
		if r.detached[id] {
			continue
		}
		if attachment.TenantID == tenantID && attachment.SessionID == sessionID {
			out := cloneAttachment(attachment)
			if artifact, ok := r.artifacts[attachment.ArtifactID]; ok {
				out.Artifact = cloneArtifact(artifact)
			}
			attachments = append(attachments, out)
		}
	}
	return attachments, nil
}

func (r *memoryAssetRepo) IsArtifactAttached(_ context.Context, tenantID, sessionID, artifactID string) (bool, error) {
	for id, attachment := range r.attachments {
		if r.detached[id] {
			continue
		}
		if attachment.TenantID == tenantID &&
			attachment.SessionID == sessionID &&
			attachment.ArtifactID == artifactID {
			return true, nil
		}
	}
	return false, nil
}

func (r *memoryAssetRepo) UpdateAttachment(_ context.Context, attachment *domain.SessionAssetAttachment) error {
	if r.detached[attachment.ID] {
		return domain.ErrAttachmentNotFound
	}
	existing, ok := r.attachments[attachment.ID]
	if !ok {
		return domain.ErrAttachmentNotFound
	}
	_ = existing
	r.attachments[attachment.ID] = cloneAttachment(attachment)
	return nil
}

func (r *memoryAssetRepo) DetachAsset(_ context.Context, tenantID, sessionID, attachmentID string, _ time.Time) error {
	attachment, ok := r.attachments[attachmentID]
	if !ok || attachment.TenantID != tenantID || attachment.SessionID != sessionID || r.detached[attachmentID] {
		return domain.ErrAttachmentNotFound
	}
	r.detached[attachmentID] = true
	return nil
}

func cloneArtifact(in *domain.GenerationArtifact) *domain.GenerationArtifact {
	if in == nil {
		return nil
	}
	out := *in
	if in.Metadata != nil {
		out.Metadata = cloneMetadata(in.Metadata)
	}
	return &out
}

func cloneAttachment(in *domain.SessionAssetAttachment) *domain.SessionAssetAttachment {
	if in == nil {
		return nil
	}
	out := *in
	if in.Artifact != nil {
		out.Artifact = cloneArtifact(in.Artifact)
	}
	return &out
}

func TestSessionAssetUsecase_AttachAndList(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	publisher := &recordingPublisher{}

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusScheduled,
	}

	assets.artifacts["art-1"] = &domain.GenerationArtifact{
		ID:         "art-1",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "tenant-1/jobs/job-1/final.mp4",
		URL:        "https://cdn.example.com/final.mp4",
		Status:     domain.ArtifactStatusReady,
		CreatedAt:  now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, publisher, nil, fixedClock{now: now})

	attachment, err := uc.AttachAsset(context.Background(), "tenant-1", "sess-1", "user-1", domain.AttachAssetRequest{
		ArtifactID: "art-1",
		Role:       domain.RolePrimaryVideo,
	})
	if err != nil {
		t.Fatalf("AttachAsset() error = %v", err)
	}
	if attachment.Role != domain.RolePrimaryVideo {
		t.Fatalf("role = %s, want primary_video", attachment.Role)
	}

	list, err := uc.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("asset count = %d, want 1", len(list))
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadyPersistsTimestamp(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusPreparing,
	}

	timestampMS := 84
	frameIndex := 2
	assets.artifacts["art-frame"] = &domain.GenerationArtifact{
		ID:          "art-frame",
		TenantID:    "tenant-1",
		JobID:       "job-1",
		Type:        domain.ArtifactTypeFrame,
		StorageKey:  "tenant-1/jobs/job-1/frames/000002.png",
		URL:         "https://cdn.example.com/000002.png",
		FrameIndex:  &frameIndex,
		TimestampMS: &timestampMS,
		Status:      domain.ArtifactStatusReady,
		Metadata: map[string]any{
			"frame_rate": 24,
		},
		CreatedAt: now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-frame",
		Type:       domain.ArtifactTypeFrame,
	})
	if err != nil {
		t.Fatalf("HandleAIArtifactReady() error = %v", err)
	}

	artifact, err := assets.GetArtifact(context.Background(), "tenant-1", "art-frame")
	if err != nil {
		t.Fatalf("GetArtifact() error = %v", err)
	}
	if artifact.TimestampMS == nil || *artifact.TimestampMS != timestampMS {
		t.Fatalf("timestamp_ms = %v, want %d", artifact.TimestampMS, timestampMS)
	}

	attachments, err := assets.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(attachments))
	}
	if attachments[0].Role != domain.RoleOverlay {
		t.Fatalf("role = %s, want overlay for frame artifact", attachments[0].Role)
	}
	if attachments[0].PlaybackConfig.StartOffsetMS != timestampMS {
		t.Fatalf("start_offset_ms = %d, want %d", attachments[0].PlaybackConfig.StartOffsetMS, timestampMS)
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadyUsesMetadataForAttachPlan(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	timeline := &recordingTimelineManager{}

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}

	durationMS := 120000
	assets.artifacts["art-bgm"] = &domain.GenerationArtifact{
		ID:         "art-bgm",
		TenantID:   "tenant-1",
		JobID:      "job-1",
		Type:       domain.ArtifactTypeAudio,
		StorageKey: "tenant-1/jobs/job-1/bgm.mp3",
		URL:        "https://cdn.example.com/bgm.mp3",
		DurationMS: &durationMS,
		Status:     domain.ArtifactStatusReady,
		Metadata: map[string]any{
			"background_music": true,
			"volume_level":     25,
			"timeline": map[string]any{
				"start_ms": 5000,
			},
		},
		CreatedAt: now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, timeline, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-bgm",
	})
	if err != nil {
		t.Fatalf("HandleAIArtifactReady() error = %v", err)
	}

	attachments, err := assets.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(attachments))
	}
	attachment := attachments[0]
	if attachment.Role != domain.RoleAudioTrack {
		t.Fatalf("role = %s, want audio_track", attachment.Role)
	}
	if !attachment.PlaybackConfig.Loop {
		t.Fatal("loop = false, want true for background music")
	}
	if attachment.PlaybackConfig.Volume != 0.25 {
		t.Fatalf("volume = %.2f, want 0.25", attachment.PlaybackConfig.Volume)
	}
	if attachment.PlaybackConfig.StartOffsetMS != 5000 {
		t.Fatalf("start_offset_ms = %d, want 5000", attachment.PlaybackConfig.StartOffsetMS)
	}
	if timeline.builds != 1 {
		t.Fatalf("timeline builds = %d, want 1", timeline.builds)
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadyIsIdempotent(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	timeline := &recordingTimelineManager{}

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}
	durationMS := 45000
	assets.artifacts["art-video"] = &domain.GenerationArtifact{
		ID:         "art-video",
		TenantID:   "tenant-1",
		JobID:      "job-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "tenant-1/jobs/job-1/final.mp4",
		URL:        "https://cdn.example.com/final.mp4",
		Format:     "mp4",
		DurationMS: &durationMS,
		Status:     domain.ArtifactStatusReady,
		CreatedAt:  now,
	}
	req := domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-video",
		Type:       domain.ArtifactTypeVideo,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, timeline, fixedClock{now: now})
	if err := uc.HandleAIArtifactReady(context.Background(), req); err != nil {
		t.Fatalf("first HandleAIArtifactReady() error = %v", err)
	}
	if err := uc.HandleAIArtifactReady(context.Background(), req); err != nil {
		t.Fatalf("second HandleAIArtifactReady() error = %v", err)
	}

	attachments, err := assets.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(attachments))
	}
	if timeline.builds != 1 {
		t.Fatalf("timeline builds = %d, want 1", timeline.builds)
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadyRequiresStoredArtifact(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "missing-artifact",
	})
	if !errors.Is(err, domain.ErrAIArtifactNotStored) {
		t.Fatalf("expected ErrAIArtifactNotStored, got %v", err)
	}

	attachments, err := assets.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(attachments) != 0 {
		t.Fatalf("attachments = %d, want 0", len(attachments))
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadyRejectsNotReadyStoredArtifact(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}
	assets.artifacts["art-audio"] = &domain.GenerationArtifact{
		ID:         "art-audio",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeAudio,
		StorageKey: "tenant-1/jobs/job-1/audio.mp3",
		URL:        "https://cdn.example.com/audio.mp3",
		Status:     domain.ArtifactStatusPending,
		CreatedAt:  now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-audio",
	})
	if !errors.Is(err, domain.ErrArtifactNotReady) {
		t.Fatalf("expected ErrArtifactNotReady, got %v", err)
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadyRejectsNotificationTypeMismatch(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}
	assets.artifacts["art-audio"] = &domain.GenerationArtifact{
		ID:         "art-audio",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeAudio,
		StorageKey: "tenant-1/jobs/job-1/audio.mp3",
		URL:        "https://cdn.example.com/audio.mp3",
		Status:     domain.ArtifactStatusReady,
		CreatedAt:  now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-audio",
		Type:       domain.ArtifactTypeVideo,
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation, got %v", err)
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadySkipsNonPlayableText(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	publisher := &recordingPublisher{}

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}
	assets.artifacts["art-text"] = &domain.GenerationArtifact{
		ID:         "art-text",
		TenantID:   "tenant-1",
		JobID:      "job-1",
		Type:       domain.ArtifactTypeText,
		StorageKey: "tenant-1/jobs/job-1/script.json",
		URL:        "https://cdn.example.com/script.json",
		Status:     domain.ArtifactStatusReady,
		CreatedAt:  now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, publisher, nil, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-text",
		Type:       domain.ArtifactTypeText,
	})
	if err != nil {
		t.Fatalf("HandleAIArtifactReady() error = %v", err)
	}

	attachments, err := assets.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(attachments) != 0 {
		t.Fatalf("attachments = %d, want 0", len(attachments))
	}
	if !hasPublishedEvent(publisher.events, domain.EventSessionAssetAutoAttachSkipped) {
		t.Fatalf("expected %s event, got %#v", domain.EventSessionAssetAutoAttachSkipped, publisher.events)
	}
}

func TestSessionAssetUsecase_HandleAIArtifactReadySkipsTerminalSession(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusEnded,
	}
	assets.artifacts["art-video"] = &domain.GenerationArtifact{
		ID:         "art-video",
		TenantID:   "tenant-1",
		JobID:      "job-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "tenant-1/jobs/job-1/final.mp4",
		URL:        "https://cdn.example.com/final.mp4",
		Status:     domain.ArtifactStatusReady,
		CreatedAt:  now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
	err := uc.HandleAIArtifactReady(context.Background(), domain.AIArtifactReadyPayload{
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-video",
		Type:       domain.ArtifactTypeVideo,
	})
	if err != nil {
		t.Fatalf("HandleAIArtifactReady() error = %v", err)
	}
	attachments, err := assets.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(attachments) != 0 {
		t.Fatalf("attachments = %d, want 0", len(attachments))
	}
}

func TestSessionAssetUsecase_RejectTerminalSession(t *testing.T) {
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusEnded,
	}
	assets.artifacts["art-1"] = &domain.GenerationArtifact{
		ID:         "art-1",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "key",
		URL:        "https://example.com/v.mp4",
		Status:     domain.ArtifactStatusReady,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: time.Now().UTC()})
	_, err := uc.AttachAsset(context.Background(), "tenant-1", "sess-1", "user-1", domain.AttachAssetRequest{
		ArtifactID: "art-1",
		Role:       domain.RoleIntro,
	})
	if !errors.Is(err, domain.ErrSessionNotEditable) {
		t.Fatalf("expected ErrSessionNotEditable, got %v", err)
	}
}

func TestSessionAssetUsecase_RejectNotReadyArtifact(t *testing.T) {
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusReady,
	}
	assets.artifacts["art-1"] = &domain.GenerationArtifact{
		ID:         "art-1",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "key",
		URL:        "https://example.com/v.mp4",
		Status:     domain.ArtifactStatusPending,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: time.Now().UTC()})
	_, err := uc.AttachAsset(context.Background(), "tenant-1", "sess-1", "user-1", domain.AttachAssetRequest{
		ArtifactID: "art-1",
		Role:       domain.RoleIntro,
	})
	if !errors.Is(err, domain.ErrArtifactNotReady) {
		t.Fatalf("expected ErrArtifactNotReady, got %v", err)
	}
}

func TestSessionAssetUsecase_DetachAsset(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}
	assets.artifacts["art-1"] = &domain.GenerationArtifact{
		ID:         "art-1",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "key",
		URL:        "https://example.com/v.mp4",
		Status:     domain.ArtifactStatusReady,
	}
	assets.attachments["att-1"] = &domain.SessionAssetAttachment{
		ID:         "att-1",
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-1",
		Role:       domain.RolePrimaryVideo,
		AttachedAt: now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
	if err := uc.DetachSessionAsset(context.Background(), "tenant-1", "sess-1", "att-1", "user-1"); err != nil {
		t.Fatalf("DetachSessionAsset() error = %v", err)
	}

	list, err := uc.ListSessionAssets(context.Background(), "tenant-1", "sess-1")
	if err != nil {
		t.Fatalf("ListSessionAssets() error = %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected 0 assets after detach, got %d", len(list))
	}
}

func TestSessionAssetUsecase_UpdateAndDetachRebuildTimeline(t *testing.T) {
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	timeline := &recordingTimelineManager{}

	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Status:   domain.StatusLive,
	}
	assets.artifacts["art-1"] = &domain.GenerationArtifact{
		ID:         "art-1",
		TenantID:   "tenant-1",
		Type:       domain.ArtifactTypeVideo,
		StorageKey: "key",
		URL:        "https://example.com/v.mp4",
		Status:     domain.ArtifactStatusReady,
	}
	assets.attachments["att-1"] = &domain.SessionAssetAttachment{
		ID:         "att-1",
		TenantID:   "tenant-1",
		SessionID:  "sess-1",
		ArtifactID: "art-1",
		Role:       domain.RolePrimaryVideo,
		AttachedAt: now,
	}

	uc := NewSessionAssetUsecase(sessions, assets, nil, timeline, fixedClock{now: now})
	role := domain.RoleOverlay
	if _, err := uc.UpdateSessionAsset(context.Background(), "tenant-1", "sess-1", "att-1", "user-1", domain.UpdateSessionAssetRequest{
		Role: &role,
	}); err != nil {
		t.Fatalf("UpdateSessionAsset() error = %v", err)
	}
	if err := uc.DetachSessionAsset(context.Background(), "tenant-1", "sess-1", "att-1", "user-1"); err != nil {
		t.Fatalf("DetachSessionAsset() error = %v", err)
	}
	if timeline.builds != 2 {
		t.Fatalf("timeline builds = %d, want 2", timeline.builds)
	}
}

func hasPublishedEvent(events []domain.StreamLifecycleEvent, eventType string) bool {
	for _, event := range events {
		if event.EventType == eventType {
			return true
		}
	}
	return false
}
