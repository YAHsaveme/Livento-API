package usecase

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type queuedTTSVoiceProfileRepo struct {
	*memoryTTSVoiceProfileRepo
	due []*domain.TTSVoiceProfileOperation
}

func (r *queuedTTSVoiceProfileRepo) LeaseDueTTSVoiceProfileOperations(
	_ context.Context,
	workerID string,
	now, leaseUntil time.Time,
	limit int,
) ([]*domain.TTSVoiceProfileOperation, error) {
	if len(r.due) == 0 || limit < 1 {
		return nil, nil
	}
	operation := r.due[0]
	r.due = r.due[1:]
	operation.State = domain.TTSVoiceOperationStateLeased
	operation.LeaseOwner = workerID
	operation.LeaseToken = "44444444-4444-4444-8444-444444444444"
	operation.LeaseExpiresAt = &leaseUntil
	operation.LastAttemptAt = &now
	operation.AttemptCount++
	r.operation = operation
	copy := *operation
	return []*domain.TTSVoiceProfileOperation{&copy}, nil
}

func TestTTSVoiceReconcilerRetriesPresetWithStableIdentity(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	operation := &domain.TTSVoiceProfileOperation{
		ID: "22222222-2222-4222-8222-222222222222", TenantID: "tenant-a",
		ProfileID:          "11111111-1111-4111-8111-111111111111",
		State:              domain.TTSVoiceOperationStateRetryWait,
		ProviderRequestKey: strings.Repeat("b", 64),
		ProfileKind:        domain.TTSVoiceProfileKindPreset,
		DisplayName:        "Minh Đức", Style: "natural",
	}
	memory := &memoryTTSVoiceProfileRepo{
		profile: &domain.TTSVoiceProfile{
			ID: operation.ProfileID, TenantID: operation.TenantID,
			Status:      domain.TTSVoiceProfileStatusProvisioning,
			ProfileKind: operation.ProfileKind, DisplayName: operation.DisplayName,
		},
	}
	repo := &queuedTTSVoiceProfileRepo{memoryTTSVoiceProfileRepo: memory, due: []*domain.TTSVoiceProfileOperation{operation}}
	provider := &fakeTTSVoiceProvider{configured: true}
	reconciler := NewTTSVoiceProfileReconciler(repo, provider, TTSVoiceProfileReconcilerOptions{
		WorkerID: "worker-a", Clock: func() time.Time { return now }, BatchSize: 2,
	})

	processed, err := reconciler.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce() error = %v", err)
	}
	if processed != 1 || provider.created != 1 || provider.lastRequestIdentity != operation.ProviderRequestKey {
		t.Fatalf("processed=%d provider_calls=%d request_identity=%q", processed, provider.created, provider.lastRequestIdentity)
	}
	if memory.profile.Status != domain.TTSVoiceProfileStatusActive || memory.operation.State != domain.TTSVoiceOperationStateCompleted {
		t.Fatalf("profile=%#v operation=%#v", memory.profile, memory.operation)
	}
}

func TestTTSVoiceReconcilerVerifiesKnownProviderIDWithoutRecreatingClone(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	operation := &domain.TTSVoiceProfileOperation{
		ID: "22222222-2222-4222-8222-222222222222", TenantID: "tenant-a",
		ProfileID:          "11111111-1111-4111-8111-111111111111",
		State:              domain.TTSVoiceOperationStateRetryWait,
		ProviderRequestKey: strings.Repeat("c", 64),
		ProviderProfileID:  "provider-secret-voice-id",
		ProfileKind:        domain.TTSVoiceProfileKindCloned,
		DisplayName:        "Giọng Livento", Style: "natural",
	}
	memory := &memoryTTSVoiceProfileRepo{
		profile: &domain.TTSVoiceProfile{
			ID: operation.ProfileID, TenantID: operation.TenantID,
			Status:      domain.TTSVoiceProfileStatusProvisioning,
			ProfileKind: operation.ProfileKind, DisplayName: operation.DisplayName,
		},
	}
	repo := &queuedTTSVoiceProfileRepo{memoryTTSVoiceProfileRepo: memory, due: []*domain.TTSVoiceProfileOperation{operation}}
	provider := &fakeTTSVoiceProvider{
		configured: true,
		getProfile: &TTSVoiceProviderProfile{
			ID: operation.ProviderProfileID, TenantID: operation.TenantID,
			ProfileKind: operation.ProfileKind, DisplayName: operation.DisplayName,
		},
	}
	reconciler := NewTTSVoiceProfileReconciler(repo, provider, TTSVoiceProfileReconcilerOptions{
		WorkerID: "worker-a", Clock: func() time.Time { return now }, BatchSize: 1,
	})

	processed, err := reconciler.ReconcileOnce(context.Background())
	if err != nil {
		t.Fatalf("ReconcileOnce() error = %v", err)
	}
	if processed != 1 || provider.created != 0 || memory.profile.Status != domain.TTSVoiceProfileStatusActive {
		t.Fatalf("processed=%d create_calls=%d profile=%#v", processed, provider.created, memory.profile)
	}
}

func TestTTSVoiceReconcilerHoldsMismatchedProviderMetadataForReview(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	operation := &domain.TTSVoiceProfileOperation{
		ID: "22222222-2222-4222-8222-222222222222", TenantID: "tenant-a",
		ProfileID:          "11111111-1111-4111-8111-111111111111",
		State:              domain.TTSVoiceOperationStateRetryWait,
		ProviderRequestKey: strings.Repeat("d", 64), ProviderProfileID: "provider-secret-voice-id",
		ProfileKind: domain.TTSVoiceProfileKindCloned, DisplayName: "Giọng Livento", Style: "natural",
	}
	memory := &memoryTTSVoiceProfileRepo{profile: &domain.TTSVoiceProfile{
		ID: operation.ProfileID, TenantID: operation.TenantID,
		Status: domain.TTSVoiceProfileStatusProvisioning,
	}}
	repo := &queuedTTSVoiceProfileRepo{memoryTTSVoiceProfileRepo: memory, due: []*domain.TTSVoiceProfileOperation{operation}}
	provider := &fakeTTSVoiceProvider{configured: true, getProfile: &TTSVoiceProviderProfile{
		ID: operation.ProviderProfileID, TenantID: "tenant-b",
		ProfileKind: operation.ProfileKind, DisplayName: operation.DisplayName,
	}}
	reconciler := NewTTSVoiceProfileReconciler(repo, provider, TTSVoiceProfileReconcilerOptions{
		WorkerID: "worker-a", Clock: func() time.Time { return now }, BatchSize: 1,
	})

	if _, err := reconciler.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("ReconcileOnce() error = %v", err)
	}
	if memory.operation.State != domain.TTSVoiceOperationStateOperatorReview || memory.profile.Status != domain.TTSVoiceProfileStatusProvisioning {
		t.Fatalf("cross-tenant metadata was accepted: profile=%#v operation=%#v", memory.profile, memory.operation)
	}
}

func TestTTSVoiceReconcilerDoesNotTreatVerificationAuthErrorAsAbsence(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	operation := &domain.TTSVoiceProfileOperation{
		ID: "22222222-2222-4222-8222-222222222222", TenantID: "tenant-a",
		ProfileID:          "11111111-1111-4111-8111-111111111111",
		State:              domain.TTSVoiceOperationStateRetryWait,
		ProviderRequestKey: strings.Repeat("e", 64), ProviderProfileID: "provider-secret-voice-id",
		ProfileKind: domain.TTSVoiceProfileKindCloned, DisplayName: "Giọng Livento", Style: "natural",
	}
	memory := &memoryTTSVoiceProfileRepo{profile: &domain.TTSVoiceProfile{
		ID: operation.ProfileID, TenantID: operation.TenantID,
		Status: domain.TTSVoiceProfileStatusProvisioning,
	}}
	repo := &queuedTTSVoiceProfileRepo{memoryTTSVoiceProfileRepo: memory, due: []*domain.TTSVoiceProfileOperation{operation}}
	provider := &fakeTTSVoiceProvider{configured: true, getErr: &TTSVoiceProviderError{StatusCode: 403}}
	reconciler := NewTTSVoiceProfileReconciler(repo, provider, TTSVoiceProfileReconcilerOptions{
		WorkerID: "worker-a", Clock: func() time.Time { return now }, BatchSize: 1,
	})

	if _, err := reconciler.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("ReconcileOnce() error = %v", err)
	}
	if memory.operation.State != domain.TTSVoiceOperationStateOperatorReview || memory.profile.Status != domain.TTSVoiceProfileStatusProvisioning {
		t.Fatalf("verification auth error released unknown provider state: profile=%#v operation=%#v", memory.profile, memory.operation)
	}
}
