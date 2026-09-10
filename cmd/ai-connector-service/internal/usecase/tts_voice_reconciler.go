package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	defaultTTSVoiceReconcileInterval = 15 * time.Second
	defaultTTSVoiceReconcileLease    = 90 * time.Second
	defaultTTSVoiceReconcileBatch    = 20
	defaultTTSVoiceReconcileAttempts = 12
)

type TTSVoiceProfileReconcilerOptions struct {
	WorkerID    string
	Interval    time.Duration
	Lease       time.Duration
	BatchSize   int
	MaxAttempts int
	Clock       func() time.Time
	Logger      *slog.Logger
}

type TTSVoiceProfileReconciliationStatus struct {
	Ready         bool                                `json:"ready"`
	LastSweepAt   *time.Time                          `json:"last_sweep_at,omitempty"`
	LastErrorCode string                              `json:"last_error_code,omitempty"`
	Counts        domain.TTSVoiceReconciliationCounts `json:"counts"`
}

// TTSVoiceProfileReconciler drives only operations that the upstream contract
// makes safe to repeat: idempotent preset seeding, or GET verification when a
// provider profile ID was durably captured. It never replays an ambiguous
// cloned enrollment.
type TTSVoiceProfileReconciler struct {
	repo        domain.TTSVoiceProfileRepository
	provider    TTSVoiceProviderClient
	workerID    string
	interval    time.Duration
	lease       time.Duration
	batchSize   int
	maxAttempts int
	clock       func() time.Time
	logger      *slog.Logger

	mu            sync.RWMutex
	lastSweepAt   *time.Time
	lastErrorCode string
}

func NewTTSVoiceProfileReconciler(
	repo domain.TTSVoiceProfileRepository,
	provider TTSVoiceProviderClient,
	opts TTSVoiceProfileReconcilerOptions,
) *TTSVoiceProfileReconciler {
	if repo == nil || provider == nil || !provider.Configured() {
		return nil
	}
	opts.WorkerID = strings.TrimSpace(opts.WorkerID)
	if opts.WorkerID == "" {
		opts.WorkerID = "tts-voice-reconciler-" + uuid.NewString()
	}
	if opts.Interval < time.Second || opts.Interval > 10*time.Minute {
		opts.Interval = defaultTTSVoiceReconcileInterval
	}
	if opts.Lease < 5*time.Second || opts.Lease > 30*time.Minute {
		opts.Lease = defaultTTSVoiceReconcileLease
	}
	if opts.BatchSize < 1 || opts.BatchSize > 100 {
		opts.BatchSize = defaultTTSVoiceReconcileBatch
	}
	if opts.MaxAttempts < 1 || opts.MaxAttempts > 100 {
		opts.MaxAttempts = defaultTTSVoiceReconcileAttempts
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &TTSVoiceProfileReconciler{
		repo: repo, provider: provider, workerID: opts.WorkerID,
		interval: opts.Interval, lease: opts.Lease, batchSize: opts.BatchSize,
		maxAttempts: opts.MaxAttempts, clock: opts.Clock, logger: opts.Logger,
	}
}

func (r *TTSVoiceProfileReconciler) Run(ctx context.Context) {
	if r == nil {
		return
	}
	r.sweepAndRecord(ctx)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.sweepAndRecord(ctx)
		}
	}
}

func (r *TTSVoiceProfileReconciler) ReconcileOnce(ctx context.Context) (int, error) {
	if r == nil || r.repo == nil || r.provider == nil || !r.provider.Configured() {
		return 0, domain.ErrTTSVoiceProviderUnavailable
	}
	now := r.clock()
	recovered, err := r.repo.RecoverExpiredTTSVoiceProfileOperations(ctx, now)
	if err != nil {
		return 0, fmt.Errorf("recover expired TTS voice leases: %w", err)
	}
	processed := int(recovered)
	// Lease one record immediately before processing it. A whole batch leased
	// at once could expire while earlier provider calls are still running.
	for index := 0; index < r.batchSize; index++ {
		now = r.clock()
		operations, err := r.repo.LeaseDueTTSVoiceProfileOperations(
			ctx, r.workerID, now, now.Add(r.lease), 1,
		)
		if err != nil {
			return processed, fmt.Errorf("lease due TTS voice operations: %w", err)
		}
		if len(operations) == 0 {
			break
		}
		operation := operations[0]
		if operation != nil {
			processed++
			if err := r.reconcileOperation(ctx, operation); err != nil {
				r.logger.Warn("TTS voice reconciliation operation deferred", "error_code", ttsVoiceProviderErrorCode(err))
			}
		}
	}
	return processed, nil
}

func (r *TTSVoiceProfileReconciler) Ready() bool {
	if r == nil {
		return true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastSweepAt != nil && r.lastErrorCode == ""
}

func (r *TTSVoiceProfileReconciler) Status(ctx context.Context) TTSVoiceProfileReconciliationStatus {
	status := TTSVoiceProfileReconciliationStatus{Ready: r.Ready()}
	if r == nil {
		status.Ready = true
		return status
	}
	r.mu.RLock()
	if r.lastSweepAt != nil {
		copy := *r.lastSweepAt
		status.LastSweepAt = &copy
	}
	status.LastErrorCode = r.lastErrorCode
	r.mu.RUnlock()
	counts, err := r.repo.TTSVoiceProfileReconciliationCounts(ctx)
	if err != nil {
		status.Ready = false
		status.LastErrorCode = "reconciliation_counts_unavailable"
		return status
	}
	status.Counts = counts
	return status
}

func (r *TTSVoiceProfileReconciler) sweepAndRecord(ctx context.Context) {
	processed, err := r.ReconcileOnce(ctx)
	now := r.clock()
	r.mu.Lock()
	if err != nil {
		r.lastErrorCode = "reconciliation_sweep_failed"
	} else {
		r.lastSweepAt = &now
		r.lastErrorCode = ""
	}
	r.mu.Unlock()
	if err != nil {
		r.logger.Error("TTS voice reconciliation sweep failed", "error", err)
		return
	}
	if processed > 0 {
		r.logger.Info("TTS voice reconciliation sweep completed", "processed", processed)
	}
}

func (r *TTSVoiceProfileReconciler) reconcileOperation(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
) error {
	if operation.AttemptCount > r.maxAttempts {
		return r.repo.ReviewTTSVoiceProfileOperation(
			ctx, operation, operation.ProviderProfileID, "retry_budget_exhausted", r.clock(),
		)
	}
	if operation.ProviderProfileID != "" {
		return r.verifyKnownProviderProfile(ctx, operation)
	}
	if operation.ProfileKind != domain.TTSVoiceProfileKindPreset {
		// This guard is defense in depth; the repository never leases an
		// unknown cloned operation to the worker.
		return r.repo.ReviewTTSVoiceProfileOperation(
			ctx, operation, "", "clone_outcome_unknown", r.clock(),
		)
	}
	providerProfile, err := r.provider.CreateProfile(ctx, operation.TenantID, TTSVoiceProviderCreateRequest{
		DisplayName:     operation.DisplayName,
		Style:           operation.Style,
		Preset:          true,
		RequestIdentity: operation.ProviderRequestKey,
	})
	if err != nil {
		return r.handleRetryableProviderFailure(ctx, operation, err)
	}
	if !ttsVoiceProviderProfileMatches(operation, providerProfile) {
		providerProfileID := ""
		if providerProfile != nil {
			providerProfileID = strings.TrimSpace(providerProfile.ID)
		}
		if providerProfileID != "" && r.provider.DeleteProfile(ctx, operation.TenantID, providerProfileID) != nil {
			return r.repo.ReviewTTSVoiceProfileOperation(ctx, operation, providerProfileID, "provider_metadata_mismatch", r.clock())
		}
		return r.repo.FailTTSVoiceProfileOperation(ctx, operation, "provider_metadata_mismatch", r.clock())
	}
	_, err = r.repo.CompleteTTSVoiceProfileOperation(ctx, operation, providerProfile.ID, r.clock())
	if err == nil {
		return nil
	}
	next := r.clock().Add(ttsVoiceRetryBackoff(operation.AttemptCount, operation.ProviderRequestKey))
	_ = r.repo.RetryTTSVoiceProfileOperation(ctx, operation, providerProfile.ID, "activation_persist_unknown", next)
	return err
}

func (r *TTSVoiceProfileReconciler) verifyKnownProviderProfile(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
) error {
	profile, err := r.provider.GetProfile(ctx, operation.TenantID, operation.ProviderProfileID)
	if err != nil {
		var providerErr *TTSVoiceProviderError
		if errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusNotFound {
			return r.repo.FailTTSVoiceProfileOperation(ctx, operation, "provider_profile_absent", r.clock())
		}
		return r.handleVerificationFailure(ctx, operation, err)
	}
	if !ttsVoiceProviderProfileMatches(operation, profile) || profile.TenantID != operation.TenantID {
		return r.repo.ReviewTTSVoiceProfileOperation(
			ctx, operation, operation.ProviderProfileID, "provider_metadata_mismatch", r.clock(),
		)
	}
	_, err = r.repo.CompleteTTSVoiceProfileOperation(ctx, operation, profile.ID, r.clock())
	return err
}

func (r *TTSVoiceProfileReconciler) handleVerificationFailure(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	providerErr error,
) error {
	errorCode := "verification_" + ttsVoiceProviderErrorCode(providerErr)
	var httpErr *TTSVoiceProviderError
	if errors.As(providerErr, &httpErr) && httpErr.StatusCode >= 400 && httpErr.StatusCode < 500 {
		// Unlike a create rejection, an authorization/validation error on GET
		// does not prove that a known provider profile is absent.
		return r.repo.ReviewTTSVoiceProfileOperation(
			ctx, operation, operation.ProviderProfileID, errorCode, r.clock(),
		)
	}
	if operation.AttemptCount >= r.maxAttempts {
		return r.repo.ReviewTTSVoiceProfileOperation(
			ctx, operation, operation.ProviderProfileID, "retry_budget_exhausted_"+errorCode, r.clock(),
		)
	}
	next := r.clock().Add(ttsVoiceRetryBackoff(operation.AttemptCount, operation.ProviderRequestKey))
	if err := r.repo.RetryTTSVoiceProfileOperation(
		ctx, operation, operation.ProviderProfileID, errorCode, next,
	); err != nil {
		return err
	}
	return providerErr
}

func (r *TTSVoiceProfileReconciler) handleRetryableProviderFailure(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	providerErr error,
) error {
	errorCode := ttsVoiceProviderErrorCode(providerErr)
	if ttsVoiceProviderDefinitivelyRejected(providerErr) {
		return r.repo.FailTTSVoiceProfileOperation(ctx, operation, errorCode, r.clock())
	}
	if operation.AttemptCount >= r.maxAttempts {
		return r.repo.ReviewTTSVoiceProfileOperation(
			ctx, operation, operation.ProviderProfileID, "retry_budget_exhausted_"+errorCode, r.clock(),
		)
	}
	next := r.clock().Add(ttsVoiceRetryBackoff(operation.AttemptCount, operation.ProviderRequestKey))
	if err := r.repo.RetryTTSVoiceProfileOperation(
		ctx, operation, operation.ProviderProfileID, errorCode, next,
	); err != nil {
		return err
	}
	return providerErr
}

func ttsVoiceProviderProfileMatches(operation *domain.TTSVoiceProfileOperation, profile *TTSVoiceProviderProfile) bool {
	return operation != nil && profile != nil && strings.TrimSpace(profile.ID) != "" &&
		profile.ProfileKind == operation.ProfileKind && profile.DisplayName == operation.DisplayName
}
