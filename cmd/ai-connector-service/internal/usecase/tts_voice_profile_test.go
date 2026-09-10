package usecase

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type memoryTTSVoiceProfileRepo struct {
	profile     *domain.TTSVoiceProfile
	operation   *domain.TTSVoiceProfileOperation
	claimErr    error
	completeErr error
	tenants     []string
	reviewed    int
	retried     int
}

func (r *memoryTTSVoiceProfileRepo) ClaimTTSVoiceProfile(_ context.Context, profile *domain.TTSVoiceProfile) (*domain.TTSVoiceProfileClaim, error) {
	r.tenants = append(r.tenants, profile.TenantID)
	if r.claimErr != nil {
		return nil, r.claimErr
	}
	copy := *profile
	copy.ID = "11111111-1111-4111-8111-111111111111"
	copy.CreatedAt = time.Date(2026, 8, 24, 8, 0, 0, 0, time.UTC)
	copy.UpdatedAt = copy.CreatedAt
	r.profile = &copy
	r.operation = &domain.TTSVoiceProfileOperation{
		ID: "22222222-2222-4222-8222-222222222222", TenantID: copy.TenantID,
		ProfileID: copy.ID, State: domain.TTSVoiceOperationStatePending,
		ProviderRequestKey: strings.Repeat("a", 64), ProfileKind: copy.ProfileKind,
		DisplayName: copy.DisplayName, Style: copy.Style,
	}
	return &domain.TTSVoiceProfileClaim{Profile: r.profile, Operation: r.operation, Acquired: true}, nil
}

func (r *memoryTTSVoiceProfileRepo) LeaseTTSVoiceProfileOperation(_ context.Context, tenantID, profileID, workerID string, now, leaseUntil time.Time) (*domain.TTSVoiceProfileOperation, error) {
	r.tenants = append(r.tenants, tenantID)
	if r.operation == nil || r.operation.TenantID != tenantID || r.operation.ProfileID != profileID || r.operation.State != domain.TTSVoiceOperationStatePending {
		return nil, domain.ErrTTSVoiceOperationLeaseLost
	}
	r.operation.State = domain.TTSVoiceOperationStateLeased
	r.operation.LeaseOwner = workerID
	r.operation.LeaseToken = "33333333-3333-4333-8333-333333333333"
	r.operation.LeaseExpiresAt = &leaseUntil
	r.operation.LastAttemptAt = &now
	r.operation.AttemptCount++
	copy := *r.operation
	return &copy, nil
}

func (r *memoryTTSVoiceProfileRepo) LeaseDueTTSVoiceProfileOperations(context.Context, string, time.Time, time.Time, int) ([]*domain.TTSVoiceProfileOperation, error) {
	return nil, nil
}

func (r *memoryTTSVoiceProfileRepo) RecoverExpiredTTSVoiceProfileOperations(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func (r *memoryTTSVoiceProfileRepo) CompleteTTSVoiceProfileOperation(_ context.Context, operation *domain.TTSVoiceProfileOperation, providerProfileID string, completedAt time.Time) (*domain.TTSVoiceProfile, error) {
	if r.completeErr != nil {
		return nil, r.completeErr
	}
	if r.operation == nil || operation == nil || r.operation.ID != operation.ID || r.operation.LeaseToken != operation.LeaseToken {
		return nil, domain.ErrTTSVoiceOperationLeaseLost
	}
	r.operation.State = domain.TTSVoiceOperationStateCompleted
	r.operation.CompletedAt = &completedAt
	return r.CompleteTTSVoiceProfile(context.Background(), operation.TenantID, operation.ProfileID, providerProfileID)
}

func (r *memoryTTSVoiceProfileRepo) FailTTSVoiceProfileOperation(_ context.Context, operation *domain.TTSVoiceProfileOperation, _ string, _ time.Time) error {
	if operation == nil {
		return domain.ErrTTSVoiceOperationLeaseLost
	}
	r.operation.State = domain.TTSVoiceOperationStateFailed
	return r.FailTTSVoiceProfile(context.Background(), operation.TenantID, operation.ProfileID)
}

func (r *memoryTTSVoiceProfileRepo) RetryTTSVoiceProfileOperation(_ context.Context, operation *domain.TTSVoiceProfileOperation, providerProfileID, _ string, next time.Time) error {
	r.retried++
	r.operation.State = domain.TTSVoiceOperationStateRetryWait
	r.operation.ProviderProfileID = providerProfileID
	r.operation.NextAttemptAt = &next
	return nil
}

func (r *memoryTTSVoiceProfileRepo) ReviewTTSVoiceProfileOperation(_ context.Context, operation *domain.TTSVoiceProfileOperation, providerProfileID, _ string, _ time.Time) error {
	r.reviewed++
	r.operation.State = domain.TTSVoiceOperationStateOperatorReview
	r.operation.ProviderProfileID = providerProfileID
	return nil
}

func (r *memoryTTSVoiceProfileRepo) TTSVoiceProfileReconciliationCounts(context.Context) (domain.TTSVoiceReconciliationCounts, error) {
	return domain.TTSVoiceReconciliationCounts{}, nil
}

func (r *memoryTTSVoiceProfileRepo) CompleteTTSVoiceProfile(_ context.Context, tenantID, profileID, providerProfileID string) (*domain.TTSVoiceProfile, error) {
	r.tenants = append(r.tenants, tenantID)
	if r.profile == nil || r.profile.TenantID != tenantID || r.profile.ID != profileID {
		return nil, domain.ErrTTSVoiceProfileNotFound
	}
	r.profile.ProviderProfileID = providerProfileID
	r.profile.Status = domain.TTSVoiceProfileStatusActive
	return r.profile, nil
}

func (r *memoryTTSVoiceProfileRepo) FailTTSVoiceProfile(_ context.Context, tenantID, profileID string) error {
	r.tenants = append(r.tenants, tenantID)
	if r.profile != nil && r.profile.ID == profileID && r.profile.TenantID == tenantID {
		r.profile.Status = domain.TTSVoiceProfileStatusFailed
	}
	return nil
}

func (r *memoryTTSVoiceProfileRepo) GetTTSVoiceProfile(_ context.Context, tenantID, profileID string) (*domain.TTSVoiceProfile, error) {
	r.tenants = append(r.tenants, tenantID)
	if r.profile == nil || r.profile.TenantID != tenantID || r.profile.ID != profileID ||
		r.profile.Status != domain.TTSVoiceProfileStatusActive {
		return nil, domain.ErrTTSVoiceProfileNotFound
	}
	copy := *r.profile
	return &copy, nil
}

func (r *memoryTTSVoiceProfileRepo) ListTTSVoiceProfiles(_ context.Context, tenantID string) ([]*domain.TTSVoiceProfile, error) {
	r.tenants = append(r.tenants, tenantID)
	if r.profile == nil || r.profile.TenantID != tenantID || r.profile.Status != domain.TTSVoiceProfileStatusActive {
		return []*domain.TTSVoiceProfile{}, nil
	}
	copy := *r.profile
	return []*domain.TTSVoiceProfile{&copy}, nil
}

func (r *memoryTTSVoiceProfileRepo) DeleteTTSVoiceProfile(_ context.Context, tenantID, profileID string, deletedAt time.Time) error {
	r.tenants = append(r.tenants, tenantID)
	if r.profile == nil || r.profile.TenantID != tenantID || r.profile.ID != profileID {
		return domain.ErrTTSVoiceProfileNotFound
	}
	r.profile.Status = domain.TTSVoiceProfileStatusDeleted
	r.profile.DeletedAt = &deletedAt
	return nil
}

type fakeTTSVoiceProvider struct {
	configured          bool
	created             int
	deleted             int
	tenants             []string
	createErr           error
	getErr              error
	getProfile          *TTSVoiceProviderProfile
	lastRequestIdentity string
}

func (p *fakeTTSVoiceProvider) Configured() bool { return p.configured }

func (p *fakeTTSVoiceProvider) CreateProfile(_ context.Context, tenantID string, req TTSVoiceProviderCreateRequest) (*TTSVoiceProviderProfile, error) {
	p.created++
	p.tenants = append(p.tenants, tenantID)
	p.lastRequestIdentity = req.RequestIdentity
	if p.createErr != nil {
		return nil, p.createErr
	}
	kind := domain.TTSVoiceProfileKindCloned
	if req.Preset {
		kind = domain.TTSVoiceProfileKindPreset
	}
	return &TTSVoiceProviderProfile{
		ID:          "provider-secret-voice-id",
		ProfileKind: kind,
		DisplayName: req.DisplayName,
	}, nil
}

func (p *fakeTTSVoiceProvider) GetProfile(_ context.Context, tenantID, providerProfileID string) (*TTSVoiceProviderProfile, error) {
	p.tenants = append(p.tenants, tenantID)
	if p.getErr != nil {
		return nil, p.getErr
	}
	if p.getProfile != nil {
		copy := *p.getProfile
		return &copy, nil
	}
	return &TTSVoiceProviderProfile{ID: providerProfileID, TenantID: tenantID, ProfileKind: domain.TTSVoiceProfileKindPreset}, nil
}

func (p *fakeTTSVoiceProvider) DeleteProfile(_ context.Context, tenantID, _ string) error {
	p.deleted++
	p.tenants = append(p.tenants, tenantID)
	return nil
}

func TestTTSVoiceProfileCreateKeepsProviderIdentityBackendOnly(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{}
	provider := &fakeTTSVoiceProvider{configured: true}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	profile, replayed, err := profiles.Create(context.Background(), "tenant-a", "owner-a", "voice-create-1", domain.CreateTTSVoiceProfileRequest{
		DisplayName: "Giọng Livento",
		Style:       "natural",
		Preset:      true,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if replayed || provider.created != 1 || profile.ProviderProfileID != "provider-secret-voice-id" || provider.lastRequestIdentity != strings.Repeat("a", 64) {
		t.Fatalf("unexpected creation result replayed=%v provider_calls=%d profile=%#v", replayed, provider.created, profile)
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		t.Fatalf("marshal public profile: %v", err)
	}
	for _, forbidden := range []string{"provider-secret-voice-id", "tenant-a", "provider_profile_id", "idempotency_key", "request_hash"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("public profile leaked %q: %s", forbidden, encoded)
		}
	}
}

func TestTTSVoiceProfileQuotaFailsBeforeProviderEnrollment(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{claimErr: domain.ErrTTSVoiceProfileQuota}
	provider := &fakeTTSVoiceProvider{configured: true}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	_, _, err := profiles.Create(context.Background(), "tenant-a", "owner-a", "voice-create-2", domain.CreateTTSVoiceProfileRequest{
		DisplayName: "Giọng bị chặn",
		Preset:      true,
	})
	if !errors.Is(err, domain.ErrTTSVoiceProfileQuota) {
		t.Fatalf("Create() error = %v, want quota error", err)
	}
	if provider.created != 0 {
		t.Fatalf("provider enrollment ran after quota denial; calls=%d", provider.created)
	}
}

func TestTTSVoiceProfileCreateNeverReplaysAmbiguousClone(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{}
	provider := &fakeTTSVoiceProvider{configured: true, createErr: domain.ErrTTSVoiceProviderUnavailable}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	_, _, err := profiles.Create(context.Background(), "tenant-a", "owner-a", "voice-clone-ambiguous", domain.CreateTTSVoiceProfileRequest{
		DisplayName:  "Giọng không rõ kết quả",
		ReferenceWAV: buildTestWAV([]byte{0, 0, 1, 0}, 24000, 1, 16),
	})
	if !errors.Is(err, domain.ErrTTSVoiceProviderUnavailable) {
		t.Fatalf("Create() error = %v", err)
	}
	if provider.created != 1 || repo.reviewed != 1 || repo.retried != 0 || repo.operation.State != domain.TTSVoiceOperationStateOperatorReview {
		t.Fatalf("ambiguous clone state provider_calls=%d reviewed=%d retried=%d operation=%#v", provider.created, repo.reviewed, repo.retried, repo.operation)
	}
	if repo.profile.Status != domain.TTSVoiceProfileStatusProvisioning {
		t.Fatalf("ambiguous clone released quota with profile status %q", repo.profile.Status)
	}
}

func TestTTSVoiceProfileCreateRetriesOnlyIdempotentPresetAfterAmbiguousFailure(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{}
	provider := &fakeTTSVoiceProvider{configured: true, createErr: domain.ErrTTSVoiceProviderUnavailable}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	_, _, err := profiles.Create(context.Background(), "tenant-a", "owner-a", "voice-preset-retry", domain.CreateTTSVoiceProfileRequest{
		DisplayName: "Minh Đức",
		Preset:      true,
	})
	if !errors.Is(err, domain.ErrTTSVoiceProviderUnavailable) {
		t.Fatalf("Create() error = %v", err)
	}
	if repo.retried != 1 || repo.reviewed != 0 || repo.operation.State != domain.TTSVoiceOperationStateRetryWait {
		t.Fatalf("preset retry state reviewed=%d retried=%d operation=%#v", repo.reviewed, repo.retried, repo.operation)
	}
}

func TestTTSVoiceProfileCreateMarksDefinitiveRejectionFailed(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{}
	provider := &fakeTTSVoiceProvider{configured: true, createErr: &TTSVoiceProviderError{StatusCode: 422}}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	_, _, err := profiles.Create(context.Background(), "tenant-a", "owner-a", "voice-invalid-preset", domain.CreateTTSVoiceProfileRequest{
		DisplayName: "Không tồn tại",
		Preset:      true,
	})
	if err == nil || repo.profile.Status != domain.TTSVoiceProfileStatusFailed || repo.operation.State != domain.TTSVoiceOperationStateFailed {
		t.Fatalf("definitive rejection error=%v profile=%#v operation=%#v", err, repo.profile, repo.operation)
	}
}

func TestTTSVoiceProfileCreateDoesNotDeleteProviderOnAmbiguousDatabaseCommit(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{completeErr: errors.New("database commit outcome unknown")}
	provider := &fakeTTSVoiceProvider{configured: true}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	_, _, err := profiles.Create(context.Background(), "tenant-a", "owner-a", "voice-db-commit", domain.CreateTTSVoiceProfileRequest{
		DisplayName:  "Giọng cần đối chiếu",
		ReferenceWAV: buildTestWAV([]byte{0, 0, 1, 0}, 24000, 1, 16),
	})
	if err == nil {
		t.Fatal("Create() error = nil, want database error")
	}
	if provider.deleted != 0 || repo.retried != 1 || repo.operation.ProviderProfileID != "provider-secret-voice-id" {
		t.Fatalf("ambiguous DB commit deleted provider: deleted=%d retried=%d operation=%#v", provider.deleted, repo.retried, repo.operation)
	}
}

func TestValidateTTSVoiceReferenceWAVBounds(t *testing.T) {
	valid := buildTestWAV([]byte{0, 0, 1, 0}, 24000, 1, 16)
	if err := validateTTSVoiceReferenceWAV(valid, int64(len(valid))); err != nil {
		t.Fatalf("valid WAV rejected: %v", err)
	}
	if err := validateTTSVoiceReferenceWAV(valid, int64(len(valid)-1)); !errors.Is(err, domain.ErrTTSVoiceReferenceTooLarge) {
		t.Fatalf("oversized WAV error = %v", err)
	}
	wrongRate := buildTestWAV([]byte{0, 0}, 12000, 1, 16)
	if err := validateTTSVoiceReferenceWAV(wrongRate, int64(len(wrongRate))); !errors.Is(err, domain.ErrTTSVoiceReferenceInvalid) {
		t.Fatalf("unsupported WAV error = %v", err)
	}
	tests := map[string]func([]byte){
		"unsupported bits": func(wav []byte) {
			binary.LittleEndian.PutUint16(wav[34:36], 12)
		},
		"invalid block align": func(wav []byte) {
			binary.LittleEndian.PutUint16(wav[32:34], 4)
		},
		"invalid byte rate": func(wav []byte) {
			binary.LittleEndian.PutUint32(wav[28:32], 1)
		},
		"partial PCM frame": func(wav []byte) {
			binary.LittleEndian.PutUint32(wav[40:44], 3)
			binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-9))
		},
		"RIFF exceeds payload": func(wav []byte) {
			binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)+100))
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			wav := buildTestWAV([]byte{0, 0, 1, 0}, 24000, 1, 16)
			mutate(wav)
			if err := validateTTSVoiceReferenceWAV(wav, int64(len(wav))); !errors.Is(err, domain.ErrTTSVoiceReferenceInvalid) {
				t.Fatalf("malformed WAV error = %v", err)
			}
		})
	}
}

func TestTTSVoiceProfileDeleteUsesAuthenticatedTenantForProviderAndRepository(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{profile: &domain.TTSVoiceProfile{
		ID:                "11111111-1111-4111-8111-111111111111",
		TenantID:          "tenant-a",
		Provider:          domain.TTSVoiceProviderAIRuntimeV1,
		ProviderProfileID: "provider-secret-voice-id",
		Status:            domain.TTSVoiceProfileStatusActive,
	}}
	provider := &fakeTTSVoiceProvider{configured: true}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	if err := profiles.Delete(context.Background(), "tenant-a", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if provider.deleted != 1 || len(provider.tenants) != 1 || provider.tenants[0] != "tenant-a" {
		t.Fatalf("provider tenant route = %#v, delete calls=%d", provider.tenants, provider.deleted)
	}
	if got := repo.tenants; len(got) != 2 || got[0] != "tenant-a" || got[1] != "tenant-a" {
		t.Fatalf("repository tenant route = %#v", got)
	}
}

func TestTTSVoiceProfileDeleteRejectsInvalidLocalIDBeforeLookup(t *testing.T) {
	repo := &memoryTTSVoiceProfileRepo{}
	provider := &fakeTTSVoiceProvider{configured: true}
	profiles := NewTTSVoiceProfileUsecase(repo, provider, TTSVoiceProfileOptions{})

	err := profiles.Delete(context.Background(), "tenant-a", "not-a-uuid")
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Delete() error = %v, want validation", err)
	}
	if len(repo.tenants) != 0 || provider.deleted != 0 {
		t.Fatalf("invalid id reached repository/provider: tenants=%#v deleted=%d", repo.tenants, provider.deleted)
	}
}
