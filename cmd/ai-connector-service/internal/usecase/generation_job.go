package usecase

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"log/slog"
	"time"
)

// AIRuntimeClient dispatches generation requests to the upstream AI runtime.
// This is an interface so we can swap in different providers (HeyGen, D-ID, etc.)
// or a test double without changing business logic.
type AIRuntimeClient interface {
	// SubmitGenerationRequest sends a job to the AI runtime and returns the
	// runtime-assigned job ID.
	SubmitGenerationRequest(ctx context.Context, req AIRuntimeRequest) (string, error)
}

// AIRuntimeRequest is the payload forwarded to the AI runtime service.
type AIRuntimeRequest struct {
	RequestID        string                         `json:"request_id"`
	IdempotencyKey   string                         `json:"idempotency_key"`
	TenantID         string                         `json:"tenant_id"`
	CallbackURL      string                         `json:"callback_url"`
	Input            domain.GenerationInput         `json:"input"`
	GenerationConfig domain.GenerationConfig        `json:"generation_config"`
	UploadTargets    map[string]domain.UploadTarget `json:"upload_targets,omitempty"`
}

type generationJobUsecase struct {
	repo               domain.GenerationJobRepository
	aiRuntime          AIRuntimeClient
	streamNotifier     StreamServiceNotifier
	budgetGuard        *BudgetGuard
	logger             *slog.Logger
	submissionDisabled bool
}

type GenerationJobOptions struct {
	BudgetGuard        *BudgetGuard
	SubmissionDisabled bool
}

// NewGenerationJobUsecase constructs the usecase with all required dependencies.
func NewGenerationJobUsecase(
	repo domain.GenerationJobRepository,
	aiRuntime AIRuntimeClient,
	streamNotifier StreamServiceNotifier,
	logger *slog.Logger,
) domain.GenerationJobUsecase {
	return NewGenerationJobUsecaseWithOptions(repo, aiRuntime, streamNotifier, logger, GenerationJobOptions{})
}

func NewGenerationJobUsecaseWithOptions(
	repo domain.GenerationJobRepository,
	aiRuntime AIRuntimeClient,
	streamNotifier StreamServiceNotifier,
	logger *slog.Logger,
	options GenerationJobOptions,
) domain.GenerationJobUsecase {
	return &generationJobUsecase{
		repo:               repo,
		aiRuntime:          aiRuntime,
		streamNotifier:     streamNotifier,
		budgetGuard:        options.BudgetGuard,
		logger:             logger,
		submissionDisabled: options.SubmissionDisabled,
	}
}

func (u *generationJobUsecase) SubmitJob(
	ctx context.Context,
	tenantID, actorID string,
	req domain.SubmitJobRequest,
) (*domain.GenerationJob, error) {
	// The current AI Runtime contract does not expose a media-generation job
	// endpoint. Keep reads/webhooks for historical records, but fail before a
	// queued job is persisted when that upstream capability is unavailable.
	if u.submissionDisabled {
		return nil, domain.ErrGenerationUnavailable
	}
	if err := validateSubmitRequest(req); err != nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrValidation, err.Error())
	}

	// Idempotency check: return existing job if the key was already submitted.
	if req.IdempotencyKey != "" {
		existing, err := u.repo.GetJobByIdempotencyKey(ctx, tenantID, req.IdempotencyKey)
		if err == nil {
			u.logger.Info("idempotent submit: returning existing job",
				"job_id", existing.ID,
				"idempotency_key", req.IdempotencyKey,
			)
			return existing, nil
		}
		if !errors.Is(err, domain.ErrJobNotFound) {
			return nil, fmt.Errorf("check idempotency key: %w", err)
		}
	}

	now := time.Now().UTC()
	jobID := uuid.NewString()
	effectiveConfig, budgetDecision, err := u.budgetGuard.EvaluateGeneration(ctx, tenantID, jobID, req.Input, req.GenerationConfig)
	if err != nil {
		return nil, err
	}
	metadata := map[string]any{}
	if budgetDecision != nil {
		metadata["budget_policy"] = budgetDecisionMetadata(*budgetDecision)
	}
	job := &domain.GenerationJob{
		ID:               jobID,
		TenantID:         tenantID,
		SessionID:        req.SessionID,
		AIHostID:         req.AIHostID,
		ScriptID:         req.ScriptID,
		IdempotencyKey:   req.IdempotencyKey,
		Status:           domain.JobStatusQueued,
		CallbackURL:      req.CallbackURL,
		Input:            req.Input,
		GenerationConfig: effectiveConfig,
		UploadTargets:    req.UploadTargets,
		Metadata:         metadata,
		CreatedBy:        actorID,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	if err := u.repo.CreateJob(ctx, job); err != nil {
		if budgetDecision != nil {
			u.budgetGuard.Release(ctx, tenantID, jobID, "generation_job_persist_failed")
		}
		if errors.Is(err, domain.ErrJobAlreadyExists) {
			return nil, domain.ErrJobAlreadyExists
		}
		return nil, fmt.Errorf("persist generation job: %w", err)
	}

	// Dispatch to AI runtime in a separate goroutine so the HTTP response is
	// returned immediately. The runtime will call back via webhook when done.
	go u.dispatchToRuntime(job)

	u.logger.Info("generation job created and dispatched",
		"job_id", job.ID,
		"tenant_id", tenantID,
		"session_id", job.SessionID,
	)
	return job, nil
}

// dispatchToRuntime sends the job to the AI runtime and marks it as processing.
func (u *generationJobUsecase) dispatchToRuntime(job *domain.GenerationJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	runtimeReq := AIRuntimeRequest{
		RequestID:        job.ID,
		IdempotencyKey:   job.IdempotencyKey,
		TenantID:         job.TenantID,
		CallbackURL:      job.CallbackURL,
		Input:            job.Input,
		GenerationConfig: job.GenerationConfig,
		UploadTargets:    job.UploadTargets,
	}

	aiJobID, err := u.aiRuntime.SubmitGenerationRequest(ctx, runtimeReq)
	now := time.Now().UTC()

	if err != nil {
		u.logger.Error("failed to dispatch job to AI runtime",
			"job_id", job.ID,
			"error", err,
		)
		_ = u.repo.UpdateJobStatus(ctx, job.TenantID, job.ID, domain.JobStatusFailed,
			domain.JobStatusPatch{ErrorMessage: err.Error()})
		u.budgetGuard.Release(ctx, job.TenantID, job.ID, "ai_runtime_dispatch_failed")
		return
	}

	u.logger.Info("job dispatched to AI runtime",
		"job_id", job.ID,
		"ai_job_id", aiJobID,
	)
	_ = u.repo.UpdateJobStatus(ctx, job.TenantID, job.ID, domain.JobStatusProcessing,
		domain.JobStatusPatch{AIJobID: aiJobID, SubmittedAt: &now})
}

func (u *generationJobUsecase) GetJob(ctx context.Context, tenantID, jobID string) (*domain.GenerationJob, error) {
	job, err := u.repo.GetJobByID(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}

	// Attach artifacts for a complete view.
	artifacts, err := u.repo.ListArtifactsByJob(ctx, tenantID, jobID)
	if err != nil {
		u.logger.Warn("could not load artifacts for job", "job_id", jobID, "error", err)
	} else {
		job.Artifacts = artifacts
	}

	return job, nil
}

func (u *generationJobUsecase) ListJobs(ctx context.Context, filter domain.ListJobsFilter) ([]*domain.GenerationJob, error) {
	return u.repo.ListJobs(ctx, filter)
}

func (u *generationJobUsecase) HandleAIWebhookEvent(ctx context.Context, event domain.AIWebhookEvent) error {
	u.logger.Info("handling AI webhook event",
		"event_id", event.EventID,
		"event_type", event.EventType,
		"ai_job_id", event.AIJobID,
		"tenant_id", event.TenantID,
	)

	switch event.EventType {

	case domain.AIEventArtifactReady, domain.AIEventFrameReady:
		return u.handleArtifactReady(ctx, event)

	case domain.AIEventGenerationCompleted:
		return u.handleGenerationCompleted(ctx, event)

	case domain.AIEventGenerationFailed:
		return u.handleGenerationFailed(ctx, event)

	case domain.AIEventUsageReported:
		// Log for FinOps — future billing logic goes here.
		u.logger.Info("AI usage reported", "payload", event.Payload)
		return nil

	case domain.AIEventResponseCompleted, domain.AIEventResponseFailed:
		// Real-time response events — handled by realtime-gateway, not this service.
		u.logger.Debug("real-time response event ignored by connector", "event_type", event.EventType)
		return nil

	default:
		u.logger.Warn("unknown AI webhook event type", "event_type", event.EventType)
		return nil
	}
}

func (u *generationJobUsecase) handleArtifactReady(ctx context.Context, event domain.AIWebhookEvent) error {
	payload, err := parseArtifactReadyEvent(event)
	if err != nil {
		return fmt.Errorf("parse artifact_ready payload: %w", err)
	}

	// Find the internal job that owns this AI job.
	job, err := u.findJobByAIJobID(ctx, event.TenantID, event.AIJobID)
	if err != nil {
		return err
	}

	// Register the artifact in our database.
	now := time.Now().UTC()
	artifactID := stableArtifactID(event, payload.ArtifactID, "artifact")

	artifact := &domain.GenerationArtifact{
		ID:             artifactID,
		TenantID:       job.TenantID,
		JobID:          job.ID,
		Type:           payload.Type,
		StorageKey:     deriveStorageKey(event, payload),
		URL:            payload.URL,
		Format:         payload.Format,
		DurationMS:     payload.DurationMS,
		FrameIndex:     payload.FrameIndex,
		TimestampMS:    payload.TimestampMS,
		ChecksumSHA256: payload.ChecksumSHA256,
		Metadata:       cloneMetadata(payload.Metadata),
		CreatedAt:      now,
	}

	if err := u.repo.RegisterArtifact(ctx, artifact); err != nil {
		return fmt.Errorf("register artifact: %w", err)
	}

	// Notify stream-service if this job is tied to a live session.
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
			Role:           payload.Role,
			SortOrder:      copyIntPtr(payload.SortOrder),
			PlaybackConfig: copyPlaybackConfig(payload.PlaybackConfig),
			AutoAttach:     copyBoolPtr(payload.AutoAttach),
		}
		if err := u.streamNotifier.NotifyArtifactReady(ctx, notification); err != nil {
			// Log but don't fail — the artifact is stored; stream-service can retry.
			u.logger.Error("failed to notify stream-service of artifact",
				"artifact_id", artifact.ID,
				"session_id", job.SessionID,
				"error", err,
			)
		}
	}

	u.logger.Info("artifact registered",
		"artifact_id", artifact.ID,
		"job_id", job.ID,
		"type", artifact.Type,
	)
	return nil
}
