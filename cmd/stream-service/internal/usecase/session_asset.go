package usecase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type sessionAssetUsecase struct {
	sessions  domain.StreamRepository
	assets    domain.SessionAssetRepository
	publisher domain.EventPublisher
	timeline  domain.TimelineManager
	clock     Clock
}

func NewSessionAssetUsecase(
	sessions domain.StreamRepository,
	assets domain.SessionAssetRepository,
	publisher domain.EventPublisher,
	timeline domain.TimelineManager,
	clock Clock,
) domain.SessionAssetUsecase {
	if clock == nil {
		clock = realClock{}
	}
	if publisher == nil {
		publisher = NoopPublisher{}
	}
	return &sessionAssetUsecase{
		sessions:  sessions,
		assets:    assets,
		publisher: publisher,
		timeline:  timeline,
		clock:     clock,
	}
}

func (u *sessionAssetUsecase) GetArtifact(ctx context.Context, tenantID, artifactID string) (*domain.GenerationArtifact, error) {
	return u.assets.GetArtifact(ctx, tenantID, artifactID)
}

func (u *sessionAssetUsecase) ListArtifactsByJob(ctx context.Context, tenantID, jobID string) ([]*domain.GenerationArtifact, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, fmt.Errorf("%w: job_id is required", domain.ErrValidation)
	}
	return u.assets.ListArtifactsByJob(ctx, tenantID, jobID)
}

func (u *sessionAssetUsecase) AttachAsset(ctx context.Context, tenantID, sessionID, actorID string, req domain.AttachAssetRequest) (*domain.SessionAssetAttachment, error) {
	session, err := u.requireSessionAllowsAssets(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}

	attachment, err := u.buildAttachment(ctx, tenantID, sessionID, actorID, req)
	if err != nil {
		return nil, err
	}

	if err := u.assets.AttachAsset(ctx, attachment); err != nil {
		if isUniqueViolation(err) || errors.Is(err, domain.ErrDuplicateAttachment) {
			return nil, domain.ErrDuplicateAttachment
		}
		return nil, err
	}

	u.publishAssetEvent(ctx, domain.EventSessionAssetAttached, tenantID, session.ID, actorID, attachmentPayload(attachment))

	// Trigger timeline rebuild
	if u.timeline != nil {
		_, _ = u.timeline.BuildTimeline(ctx, tenantID, sessionID)
	}

	return u.assets.GetAttachment(ctx, tenantID, sessionID, attachment.ID)
}

func (u *sessionAssetUsecase) BulkAttachAssets(ctx context.Context, tenantID, sessionID, actorID string, req domain.BulkAttachAssetsRequest) ([]*domain.SessionAssetAttachment, error) {
	if len(req.Assets) == 0 {
		return nil, fmt.Errorf("%w: assets list is required", domain.ErrValidation)
	}

	session, err := u.requireSessionAllowsAssets(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}

	attachments := make([]*domain.SessionAssetAttachment, 0, len(req.Assets))
	for i, item := range req.Assets {
		attachment, err := u.buildAttachment(ctx, tenantID, sessionID, actorID, item)
		if err != nil {
			return nil, fmt.Errorf("assets[%d]: %w", i, err)
		}
		attachments = append(attachments, attachment)
	}
	if atomicRepo, ok := u.assets.(domain.AtomicSessionAssetRepository); ok {
		if err := atomicRepo.AttachAssetsAtomically(ctx, tenantID, sessionID, attachments); err != nil {
			if isUniqueViolation(err) || errors.Is(err, domain.ErrDuplicateAttachment) {
				return nil, domain.ErrDuplicateAttachment
			}
			return nil, err
		}
	} else {
		// In-memory test adapters do not own a database transaction. All
		// production repositories implement the atomic extension above.
		for i, attachment := range attachments {
			if err := u.assets.AttachAsset(ctx, attachment); err != nil {
				if isUniqueViolation(err) || errors.Is(err, domain.ErrDuplicateAttachment) {
					return nil, fmt.Errorf("assets[%d]: %w", i, domain.ErrDuplicateAttachment)
				}
				return nil, err
			}
		}
	}

	attached := make([]*domain.SessionAssetAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		full, err := u.assets.GetAttachment(ctx, tenantID, sessionID, attachment.ID)
		if err != nil {
			return nil, err
		}
		attached = append(attached, full)
	}

	u.publishAssetEvent(ctx, domain.EventSessionAssetAttached, tenantID, session.ID, actorID, map[string]any{
		"count":     len(attached),
		"asset_ids": collectAttachmentIDs(attached),
	})

	// Trigger timeline rebuild
	if u.timeline != nil {
		_, _ = u.timeline.BuildTimeline(ctx, tenantID, sessionID)
	}

	return attached, nil
}

func (u *sessionAssetUsecase) ListSessionAssets(ctx context.Context, tenantID, sessionID string) ([]*domain.SessionAssetAttachment, error) {
	if _, err := u.sessions.GetSession(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}
	return u.assets.ListSessionAssets(ctx, tenantID, sessionID)
}

func (u *sessionAssetUsecase) UpdateSessionAsset(ctx context.Context, tenantID, sessionID, attachmentID, actorID string, req domain.UpdateSessionAssetRequest) (*domain.SessionAssetAttachment, error) {
	if _, err := u.requireSessionAllowsAssets(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}

	attachment, err := u.assets.GetAttachment(ctx, tenantID, sessionID, attachmentID)
	if err != nil {
		return nil, err
	}

	if req.Role != nil {
		if !req.Role.Valid() {
			return nil, fmt.Errorf("%w: invalid asset role %q", domain.ErrValidation, *req.Role)
		}
		attachment.Role = *req.Role
	}
	if req.SortOrder != nil {
		attachment.SortOrder = *req.SortOrder
	}
	if req.PlaybackConfig != nil {
		if err := validatePlaybackConfig(*req.PlaybackConfig); err != nil {
			return nil, err
		}
		attachment.PlaybackConfig = *req.PlaybackConfig
	}

	if err := u.assets.UpdateAttachment(ctx, attachment); err != nil {
		return nil, err
	}

	updated, err := u.assets.GetAttachment(ctx, tenantID, sessionID, attachmentID)
	if err != nil {
		return nil, err
	}

	u.publishAssetEvent(ctx, domain.EventSessionAssetUpdated, tenantID, sessionID, actorID, attachmentPayload(updated))
	if u.timeline != nil {
		_, _ = u.timeline.BuildTimeline(ctx, tenantID, sessionID)
	}
	return updated, nil
}

func (u *sessionAssetUsecase) DetachSessionAsset(ctx context.Context, tenantID, sessionID, attachmentID, actorID string) error {
	if _, err := u.requireSessionAllowsAssets(ctx, tenantID, sessionID); err != nil {
		return err
	}

	attachment, err := u.assets.GetAttachment(ctx, tenantID, sessionID, attachmentID)
	if err != nil {
		return err
	}

	if err := u.assets.DetachAsset(ctx, tenantID, sessionID, attachmentID, u.clock.Now()); err != nil {
		return err
	}

	u.publishAssetEvent(ctx, domain.EventSessionAssetDetached, tenantID, sessionID, actorID, attachmentPayload(attachment))
	if u.timeline != nil {
		_, _ = u.timeline.BuildTimeline(ctx, tenantID, sessionID)
	}
	return nil
}

func (u *sessionAssetUsecase) requireSessionAllowsAssets(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	session, err := u.sessions.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if !domain.SessionAllowsAssetChanges(session.Status) {
		return nil, fmt.Errorf("%w: status=%s", domain.ErrSessionNotEditable, session.Status)
	}
	return session, nil
}

func (u *sessionAssetUsecase) buildAttachment(ctx context.Context, tenantID, sessionID, actorID string, req domain.AttachAssetRequest) (*domain.SessionAssetAttachment, error) {
	artifactID := strings.TrimSpace(req.ArtifactID)
	if artifactID == "" {
		return nil, fmt.Errorf("%w: artifact_id is required", domain.ErrValidation)
	}
	if !req.Role.Valid() {
		return nil, fmt.Errorf("%w: invalid asset role %q", domain.ErrValidation, req.Role)
	}

	artifact, err := u.assets.GetArtifact(ctx, tenantID, artifactID)
	if err != nil {
		return nil, err
	}
	if artifact.Status != domain.ArtifactStatusReady {
		return nil, fmt.Errorf("%w: status=%s", domain.ErrArtifactNotReady, artifact.Status)
	}

	sortOrder := 0
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}

	playback := defaultPlaybackConfig(req.Role)
	if req.PlaybackConfig != nil {
		playback = *req.PlaybackConfig
	}
	if err := validatePlaybackConfig(playback); err != nil {
		return nil, err
	}

	return &domain.SessionAssetAttachment{
		ID:             uuid.New().String(),
		TenantID:       tenantID,
		SessionID:      sessionID,
		ArtifactID:     artifactID,
		Role:           req.Role,
		SortOrder:      sortOrder,
		PlaybackConfig: playback,
		AttachedBy:     strings.TrimSpace(actorID),
		AttachedAt:     u.clock.Now(),
	}, nil
}

func defaultPlaybackConfig(role domain.SessionAssetRole) domain.PlaybackConfig {
	config := domain.PlaybackConfig{Autoplay: true, Volume: 1.0}
	if role == domain.RoleAudioTrack {
		config.Loop = true
		config.Volume = 0.75
		config.DuckingEnabled = true
		config.DuckingLevel = 0.28
		config.FadeMS = 320
	}
	return config
}

func validatePlaybackConfig(config domain.PlaybackConfig) error {
	if math.IsNaN(config.Volume) || math.IsInf(config.Volume, 0) || config.Volume < 0 || config.Volume > 1 {
		return fmt.Errorf("%w: playback volume must be between 0 and 1", domain.ErrValidation)
	}
	if config.StartOffsetMS < 0 {
		return fmt.Errorf("%w: playback start_offset_ms cannot be negative", domain.ErrValidation)
	}
	if math.IsNaN(config.DuckingLevel) || math.IsInf(config.DuckingLevel, 0) || config.DuckingLevel < 0 || config.DuckingLevel > 1 {
		return fmt.Errorf("%w: playback ducking_level must be between 0 and 1", domain.ErrValidation)
	}
	if config.FadeMS < 0 || config.FadeMS > 5000 {
		return fmt.Errorf("%w: playback fade_ms must be between 0 and 5000", domain.ErrValidation)
	}
	return validateAssetLayout(config.Layout)
}

func (u *sessionAssetUsecase) publishAssetEvent(ctx context.Context, eventType, tenantID, sessionID, actorID string, payload map[string]any) {
	if actorID != "" {
		payload["actor_id"] = actorID
	}
	_ = u.publisher.PublishSessionEvent(ctx, domain.StreamLifecycleEvent{
		EventType:    eventType,
		EventVersion: "1.0",
		TenantID:     tenantID,
		SessionID:    sessionID,
		OccurredAt:   u.clock.Now(),
		Payload:      payload,
	})
}

func attachmentPayload(attachment *domain.SessionAssetAttachment) map[string]any {
	payload := map[string]any{
		"attachment_id": attachment.ID,
		"artifact_id":   attachment.ArtifactID,
		"role":          attachment.Role,
		"sort_order":    attachment.SortOrder,
	}
	if attachment.Artifact != nil {
		payload["artifact_type"] = attachment.Artifact.Type
		payload["artifact_url"] = attachment.Artifact.URL
	}
	return payload
}

func collectAttachmentIDs(attachments []*domain.SessionAssetAttachment) []string {
	ids := make([]string, len(attachments))
	for i, a := range attachments {
		ids[i] = a.ID
	}
	return ids
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (u *sessionAssetUsecase) HandleAIArtifactReady(ctx context.Context, req domain.AIArtifactReadyPayload) error {
	if err := validateAIArtifactReadyPayload(req); err != nil {
		return err
	}

	artifact, err := u.requireStoredAIArtifact(ctx, req)
	if err != nil {
		return err
	}

	attached, err := u.assets.IsArtifactAttached(ctx, req.TenantID, req.SessionID, req.ArtifactID)
	if err != nil {
		return fmt.Errorf("check if artifact attached: %w", err)
	}
	if attached {
		return nil
	}

	session, err := u.sessions.GetSession(ctx, req.TenantID, req.SessionID)
	if err != nil {
		return err
	}
	if !domain.SessionAllowsAssetChanges(session.Status) {
		u.publishAIAutoAttachSkipped(ctx, req, artifact, "session_not_editable")
		return nil
	}

	plan, err := buildAIAttachPlan(req, artifact)
	if err != nil {
		return err
	}
	if !plan.ShouldAttach {
		u.publishAIAutoAttachSkipped(ctx, req, artifact, plan.SkipReason)
		return nil
	}

	_, err = u.AttachAsset(ctx, req.TenantID, req.SessionID, autoAttachActorID, plan.Request)
	if err != nil && !errors.Is(err, domain.ErrDuplicateAttachment) {
		return fmt.Errorf("attach ai artifact to session: %w", err)
	}

	return nil
}

func (u *sessionAssetUsecase) requireStoredAIArtifact(ctx context.Context, req domain.AIArtifactReadyPayload) (*domain.GenerationArtifact, error) {
	artifact, err := u.assets.GetArtifact(ctx, req.TenantID, req.ArtifactID)
	if err == nil {
		if artifact.Status != domain.ArtifactStatusReady {
			return nil, fmt.Errorf("%w: status=%s", domain.ErrArtifactNotReady, artifact.Status)
		}
		if req.Type != "" && req.Type.Valid() && artifact.Type != req.Type {
			return nil, fmt.Errorf("%w: artifact_type mismatch: stored=%s notification=%s", domain.ErrValidation, artifact.Type, req.Type)
		}
		return artifact, nil
	}
	if errors.Is(err, domain.ErrArtifactNotFound) {
		return nil, fmt.Errorf("%w: artifact_id=%s", domain.ErrAIArtifactNotStored, req.ArtifactID)
	}
	return nil, fmt.Errorf("get stored ai artifact: %w", err)
}

func (u *sessionAssetUsecase) publishAIAutoAttachSkipped(ctx context.Context, req domain.AIArtifactReadyPayload, artifact *domain.GenerationArtifact, reason string) {
	if reason == "" {
		reason = "unknown"
	}
	payload := map[string]any{
		"artifact_id":   req.ArtifactID,
		"artifact_type": req.Type,
		"job_id":        req.JobID,
		"reason":        reason,
	}
	if artifact != nil {
		payload["artifact_type"] = artifact.Type
		payload["storage_key"] = artifact.StorageKey
		payload["url"] = artifact.URL
	}
	u.publishAssetEvent(ctx, domain.EventSessionAssetAutoAttachSkipped, req.TenantID, req.SessionID, autoAttachActorID, payload)
}
