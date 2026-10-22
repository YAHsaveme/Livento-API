package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

type fakeAIHostRepo struct {
	hosts             map[string]*domain.AIHost
	configs           map[string]*domain.AIHostConfig
	selectableAvatars map[string]string

	createHostErr   error
	updateHostErr   error
	deleteHostErr   error
	createConfigErr error
	archiveErr      error
	updateStatusErr error
}

func newFakeAIHostRepo() *fakeAIHostRepo {
	return &fakeAIHostRepo{
		hosts:   make(map[string]*domain.AIHost),
		configs: make(map[string]*domain.AIHostConfig),
	}
}

func (r *fakeAIHostRepo) CreateAIHost(_ context.Context, host *domain.AIHost) error {
	if r.createHostErr != nil {
		return r.createHostErr
	}
	r.hosts[host.ID] = host
	return nil
}

func (r *fakeAIHostRepo) GetAIHostByID(_ context.Context, id string) (*domain.AIHost, error) {
	return r.hosts[id], nil
}

func (r *fakeAIHostRepo) GetAIHostsByTenant(_ context.Context, tenantID string) ([]*domain.AIHost, error) {
	var hosts []*domain.AIHost
	for _, host := range r.hosts {
		if host.TenantID == tenantID {
			hosts = append(hosts, host)
		}
	}
	return hosts, nil
}

func (r *fakeAIHostRepo) UpdateAIHost(_ context.Context, host *domain.AIHost) error {
	if r.updateHostErr != nil {
		return r.updateHostErr
	}
	r.hosts[host.ID] = host
	return nil
}

func (r *fakeAIHostRepo) DeleteAIHost(_ context.Context, id string) error {
	if r.deleteHostErr != nil {
		return r.deleteHostErr
	}
	delete(r.hosts, id)
	return nil
}

func (r *fakeAIHostRepo) CreateConfig(_ context.Context, config *domain.AIHostConfig) error {
	if r.createConfigErr != nil {
		return r.createConfigErr
	}
	config.Version = len(r.configs) + 1
	r.configs[config.ID] = config
	return nil
}

func (r *fakeAIHostRepo) AvatarCatalogSelectable(_ context.Context, _, avatarCatalogID string) (string, bool, error) {
	voice, ok := r.selectableAvatars[avatarCatalogID]
	return voice, ok, nil
}

func (r *fakeAIHostRepo) GetConfigByID(_ context.Context, id string) (*domain.AIHostConfig, error) {
	return r.configs[id], nil
}

func (r *fakeAIHostRepo) GetConfigsByHostID(_ context.Context, hostID string) ([]*domain.AIHostConfig, error) {
	var configs []*domain.AIHostConfig
	for _, config := range r.configs {
		if config.AIHostID == hostID {
			configs = append(configs, config)
		}
	}
	return configs, nil
}

func (r *fakeAIHostRepo) GetActiveConfig(_ context.Context, hostID string) (*domain.AIHostConfig, error) {
	for _, config := range r.configs {
		if config.AIHostID == hostID && config.Status == domain.ConfigStatusActive {
			return config, nil
		}
	}
	return nil, nil
}

func (r *fakeAIHostRepo) UpdateConfigStatus(_ context.Context, id string, newStatus string) error {
	if r.updateStatusErr != nil {
		return r.updateStatusErr
	}
	r.configs[id].Status = newStatus
	return nil
}

func (r *fakeAIHostRepo) ArchiveActiveConfig(_ context.Context, hostID string) error {
	if r.archiveErr != nil {
		return r.archiveErr
	}
	for _, config := range r.configs {
		if config.AIHostID == hostID && config.Status == domain.ConfigStatusActive {
			config.Status = domain.ConfigStatusArchived
		}
	}
	return nil
}

func (r *fakeAIHostRepo) ActivateConfigTransaction(ctx context.Context, hostID, configID string) error {
	if err := r.ArchiveActiveConfig(ctx, hostID); err != nil {
		return err
	}
	return r.UpdateConfigStatus(ctx, configID, domain.ConfigStatusActive)
}

func TestAIHostCRUD(t *testing.T) {
	repo := newFakeAIHostRepo()
	uc := NewAIHostUsecase(repo)

	host, err := uc.CreateAIHost(context.Background(), "tenant-1", "Host A", "First host")
	if err != nil {
		t.Fatalf("CreateAIHost() error = %v", err)
	}
	if host.ID == "" || host.TenantID != "tenant-1" || host.Name != "Host A" {
		t.Fatalf("host = %#v", host)
	}

	got, err := uc.GetAIHost(context.Background(), "tenant-1", host.ID)
	if err != nil {
		t.Fatalf("GetAIHost() error = %v", err)
	}
	if got != host {
		t.Fatalf("GetAIHost() = %#v, want %#v", got, host)
	}

	updated, err := uc.UpdateAIHost(context.Background(), "tenant-1", host.ID, "Host B", "Updated")
	if err != nil {
		t.Fatalf("UpdateAIHost() error = %v", err)
	}
	if updated.Name != "Host B" || updated.Description != "Updated" {
		t.Fatalf("updated host = %#v", updated)
	}

	hosts, err := uc.GetAIHosts(context.Background(), "tenant-1")
	if err != nil {
		t.Fatalf("GetAIHosts() error = %v", err)
	}
	if len(hosts) != 1 {
		t.Fatalf("host count = %d, want 1", len(hosts))
	}

	if err := uc.DeleteAIHost(context.Background(), "tenant-1", host.ID); err != nil {
		t.Fatalf("DeleteAIHost() error = %v", err)
	}
	if repo.hosts[host.ID] != nil {
		t.Fatal("host should be deleted")
	}
}

func TestAIHostCRUDValidationAndTenantIsolation(t *testing.T) {
	repo, uc, host := aiHostFixture(t)

	if _, err := uc.CreateAIHost(context.Background(), "tenant-1", "", "missing name"); !errors.Is(err, ErrAIHostNameRequired) {
		t.Fatalf("CreateAIHost() error = %v, want ErrAIHostNameRequired", err)
	}
	if _, err := uc.GetAIHost(context.Background(), "tenant-2", host.ID); !errors.Is(err, ErrUnauthorizedAIHost) {
		t.Fatalf("GetAIHost() wrong tenant error = %v, want ErrUnauthorizedAIHost", err)
	}
	if _, err := uc.UpdateAIHost(context.Background(), "tenant-1", host.ID, "", "bad"); !errors.Is(err, ErrAIHostNameRequired) {
		t.Fatalf("UpdateAIHost() empty name error = %v, want ErrAIHostNameRequired", err)
	}

	delete(repo.hosts, host.ID)
	if _, err := uc.GetAIHost(context.Background(), "tenant-1", host.ID); !errors.Is(err, ErrAIHostNotFound) {
		t.Fatalf("GetAIHost() missing error = %v, want ErrAIHostNotFound", err)
	}
}

func TestCreateConfigVersionAvatarPin(t *testing.T) {
	const picked = "11111111-1111-4111-8111-111111111111"
	const retired = "22222222-2222-4222-8222-222222222222"
	repo, uc, host := aiHostFixture(t)
	repo.selectableAvatars = map[string]string{picked: "Hai Dang"}
	ctx := context.Background()
	pin := func(v string) *string { return &v }

	if _, err := uc.CreateConfigVersion(ctx, "tenant-1", host.ID, "user-1", validMediaProfile(), validPromptConfig(), pin(retired)); !errors.Is(err, ErrAvatarNotSelectable) {
		t.Fatalf("an avatar the tenant cannot pick must be refused, err = %v", err)
	}
	if _, err := uc.CreateConfigVersion(ctx, "tenant-1", host.ID, "user-1", validMediaProfile(), validPromptConfig(), pin("not-a-uuid")); !errors.Is(err, ErrAvatarNotSelectable) {
		t.Fatalf("a malformed id must be refused, err = %v", err)
	}
	config, err := uc.CreateConfigVersion(ctx, "tenant-1", host.ID, "user-1", validMediaProfile(), validPromptConfig(), pin(picked))
	if err != nil || config.AvatarCatalogID != picked {
		t.Fatalf("pinned config = %#v err = %v", config, err)
	}
	if config.MediaProfile.VoiceID != "Hai Dang" {
		t.Fatalf("a fresh pick must re-suggest the avatar voice, got %q", config.MediaProfile.VoiceID)
	}
	config.Status = domain.ConfigStatusActive

	// the avatar is retired later: a new version without a choice keeps the pin and is not re-validated
	repo.selectableAvatars = nil
	next, err := uc.CreateConfigVersion(ctx, "tenant-1", host.ID, "user-1", validMediaProfile(), validPromptConfig(), nil)
	if err != nil || next.AvatarCatalogID != picked {
		t.Fatalf("a new version must keep the active pin, got %#v err = %v", next, err)
	}
	// an explicit empty string clears it
	cleared, err := uc.CreateConfigVersion(ctx, "tenant-1", host.ID, "user-1", validMediaProfile(), validPromptConfig(), pin(" "))
	if err != nil || cleared.AvatarCatalogID != "" {
		t.Fatalf("an empty pick must clear the pin, got %#v err = %v", cleared, err)
	}
}

func TestCreateConfigVersionValidatesProfileAndCreatesDraft(t *testing.T) {
	_, uc, host := aiHostFixture(t)

	config, err := uc.CreateConfigVersion(context.Background(), "tenant-1", host.ID, "user-1", validMediaProfile(), validPromptConfig(), nil)
	if err != nil {
		t.Fatalf("CreateConfigVersion() error = %v", err)
	}
	if config.Status != domain.ConfigStatusDraft || config.CreatedBy != "user-1" || config.Version != 1 {
		t.Fatalf("config = %#v", config)
	}

	invalidMedia := validMediaProfile()
	invalidMedia.Resolution = "8k"
	if _, err := uc.CreateConfigVersion(context.Background(), "tenant-1", host.ID, "user-1", invalidMedia, validPromptConfig(), nil); err == nil {
		t.Fatal("CreateConfigVersion() should reject invalid resolution")
	}

	invalidMedia = validMediaProfile()
	invalidMedia.FrameCount = 0
	if _, err := uc.CreateConfigVersion(context.Background(), "tenant-1", host.ID, "user-1", invalidMedia, validPromptConfig(), nil); err == nil {
		t.Fatal("CreateConfigVersion() should reject invalid frame count")
	}

	invalidMedia = validMediaProfile()
	invalidMedia.AudioSettings.VolumeLevel = 101
	if _, err := uc.CreateConfigVersion(context.Background(), "tenant-1", host.ID, "user-1", invalidMedia, validPromptConfig(), nil); err == nil {
		t.Fatal("CreateConfigVersion() should reject invalid audio volume")
	}

	invalidPrompt := validPromptConfig()
	invalidPrompt.MaxDurationSec = 601
	if _, err := uc.CreateConfigVersion(context.Background(), "tenant-1", host.ID, "user-1", validMediaProfile(), invalidPrompt, nil); err == nil {
		t.Fatal("CreateConfigVersion() should reject invalid duration")
	}

	invalidPrompt = validPromptConfig()
	invalidPrompt.SystemPrompt = ""
	if _, err := uc.CreateConfigVersion(context.Background(), "tenant-1", host.ID, "user-1", validMediaProfile(), invalidPrompt, nil); err == nil {
		t.Fatal("CreateConfigVersion() should reject missing system prompt")
	}
}

func TestConfigTenantFilteringAndActiveConfig(t *testing.T) {
	repo, uc, host := aiHostFixture(t)
	repo.configs["tenant-1-active"] = &domain.AIHostConfig{ID: "tenant-1-active", AIHostID: host.ID, TenantID: "tenant-1", Status: domain.ConfigStatusActive}
	repo.configs["tenant-2-active"] = &domain.AIHostConfig{ID: "tenant-2-active", AIHostID: host.ID, TenantID: "tenant-2", Status: domain.ConfigStatusDraft}

	configs, err := uc.GetConfigs(context.Background(), "tenant-1", host.ID)
	if err != nil {
		t.Fatalf("GetConfigs() error = %v", err)
	}
	if len(configs) != 1 || configs[0].TenantID != "tenant-1" {
		t.Fatalf("configs = %#v", configs)
	}

	active, err := uc.GetActiveConfig(context.Background(), "tenant-1", host.ID)
	if err != nil {
		t.Fatalf("GetActiveConfig() error = %v", err)
	}
	if active.ID != "tenant-1-active" {
		t.Fatalf("active config = %#v", active)
	}
}

func TestConfigStateTransitions(t *testing.T) {
	repo, uc, host := aiHostFixture(t)
	repo.configs["active"] = &domain.AIHostConfig{ID: "active", AIHostID: host.ID, TenantID: "tenant-1", Status: domain.ConfigStatusActive}
	repo.configs["draft"] = &domain.AIHostConfig{ID: "draft", AIHostID: host.ID, TenantID: "tenant-1", Status: domain.ConfigStatusDraft}
	repo.configs["still-draft"] = &domain.AIHostConfig{ID: "still-draft", AIHostID: host.ID, TenantID: "tenant-1", Status: domain.ConfigStatusDraft}
	repo.configs["approved"] = &domain.AIHostConfig{ID: "approved", AIHostID: host.ID, TenantID: "tenant-1", Status: domain.ConfigStatusApproved}

	if err := uc.ApproveConfig(context.Background(), "tenant-1", host.ID, "draft"); err != nil {
		t.Fatalf("ApproveConfig() error = %v", err)
	}
	if repo.configs["draft"].Status != domain.ConfigStatusApproved {
		t.Fatalf("draft status = %q", repo.configs["draft"].Status)
	}

	if err := uc.ApproveConfig(context.Background(), "tenant-1", host.ID, "approved"); !errors.Is(err, ErrApproveRequiresDraft) {
		t.Fatalf("ApproveConfig() non-draft error = %v, want ErrApproveRequiresDraft", err)
	}
	if err := uc.ApproveConfig(context.Background(), "tenant-2", host.ID, "draft"); !errors.Is(err, ErrConfigMismatch) {
		t.Fatalf("ApproveConfig() wrong tenant error = %v, want ErrConfigMismatch", err)
	}

	if err := uc.ActivateConfig(context.Background(), "tenant-1", host.ID, "approved"); err != nil {
		t.Fatalf("ActivateConfig() error = %v", err)
	}
	if repo.configs["active"].Status != domain.ConfigStatusArchived {
		t.Fatalf("previous active status = %q, want archived", repo.configs["active"].Status)
	}
	if repo.configs["approved"].Status != domain.ConfigStatusActive {
		t.Fatalf("approved status = %q, want active", repo.configs["approved"].Status)
	}

	if err := uc.ActivateConfig(context.Background(), "tenant-1", host.ID, "still-draft"); !errors.Is(err, ErrActivateRequiresApproved) {
		t.Fatalf("ActivateConfig() draft error = %v, want ErrActivateRequiresApproved", err)
	}
}

func aiHostFixture(t *testing.T) (*fakeAIHostRepo, domain.AIHostUsecase, *domain.AIHost) {
	t.Helper()

	repo := newFakeAIHostRepo()
	uc := NewAIHostUsecase(repo)
	host, err := uc.CreateAIHost(context.Background(), "tenant-1", "Host A", "First host")
	if err != nil {
		t.Fatalf("CreateAIHost() fixture error = %v", err)
	}
	return repo, uc, host
}

func validMediaProfile() domain.MediaProfile {
	return domain.MediaProfile{
		StylePreset:   "cinematic",
		Resolution:    "1080p",
		FrameCount:    30,
		VoiceProvider: "elevenlabs",
		VoiceID:       "voice-1",
		AudioSettings: domain.AudioSettings{BackgroundMusic: true, VolumeLevel: 70},
	}
}

func validPromptConfig() domain.PromptConfig {
	return domain.PromptConfig{
		SystemPrompt:   "You are a helpful livestream host.",
		MaxDurationSec: 60,
		BannedKeywords: []string{"banned"},
	}
}
