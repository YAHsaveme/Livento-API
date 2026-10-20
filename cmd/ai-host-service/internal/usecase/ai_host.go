package usecase

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

var (
	ErrAIHostNotFound           = errors.New("ai host not found")
	ErrAIHostNameRequired       = errors.New("name is required")
	ErrAvatarNotSelectable      = errors.New("avatar is not available to this workspace")
	ErrUnauthorizedAIHost       = errors.New("unauthorized: host does not belong to tenant")
	ErrUnauthorizedConfig       = errors.New("unauthorized: config does not belong to tenant")
	ErrConfigMismatch           = errors.New("unauthorized or config mismatch")
	ErrApproveRequiresDraft     = errors.New("only draft configs can be approved")
	ErrActivateRequiresApproved = errors.New("only approved configs can be activated")
)

type aiHostUsecase struct {
	repo     domain.AIHostRepository
	validate *validator.Validate
}

func NewAIHostUsecase(repo domain.AIHostRepository) domain.AIHostUsecase {
	return &aiHostUsecase{
		repo:     repo,
		validate: validator.New(),
	}
}

func (u *aiHostUsecase) CreateAIHost(ctx context.Context, tenantID, name, description string) (*domain.AIHost, error) {
	if name == "" {
		return nil, ErrAIHostNameRequired
	}

	host := &domain.AIHost{
		ID:          uuid.New().String(),
		TenantID:    tenantID,
		Name:        name,
		Description: description,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}

	err := u.repo.CreateAIHost(ctx, host)
	if err != nil {
		return nil, err
	}
	return host, nil
}

func (u *aiHostUsecase) GetAIHost(ctx context.Context, tenantID, hostID string) (*domain.AIHost, error) {
	host, err := u.repo.GetAIHostByID(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if host == nil {
		return nil, ErrAIHostNotFound
	}
	if host.TenantID != tenantID {
		return nil, ErrUnauthorizedAIHost
	}
	return host, nil
}

func (u *aiHostUsecase) GetAIHosts(ctx context.Context, tenantID string) ([]*domain.AIHost, error) {
	return u.repo.GetAIHostsByTenant(ctx, tenantID)
}

func (u *aiHostUsecase) UpdateAIHost(ctx context.Context, tenantID, hostID, name, description string) (*domain.AIHost, error) {
	if name == "" {
		return nil, ErrAIHostNameRequired
	}

	host, err := u.GetAIHost(ctx, tenantID, hostID)
	if err != nil {
		return nil, err
	}

	host.Name = name
	host.Description = description
	host.UpdatedAt = time.Now().UTC()

	if err := u.repo.UpdateAIHost(ctx, host); err != nil {
		return nil, err
	}
	return host, nil
}

func (u *aiHostUsecase) DeleteAIHost(ctx context.Context, tenantID, hostID string) error {
	if _, err := u.GetAIHost(ctx, tenantID, hostID); err != nil {
		return err
	}
	return u.repo.DeleteAIHost(ctx, hostID)
}

func (u *aiHostUsecase) CreateConfigVersion(ctx context.Context, tenantID, hostID, createdBy string, mediaProfile domain.MediaProfile, promptConfig domain.PromptConfig, avatarCatalogID *string) (*domain.AIHostConfig, error) {
	// 1. Verify Host exists and belongs to tenant
	host, err := u.repo.GetAIHostByID(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if host == nil {
		return nil, ErrAIHostNotFound
	}
	if host.TenantID != tenantID {
		return nil, ErrUnauthorizedAIHost
	}

	// 2. Validate configurations using validator tags
	if err := u.validate.Struct(mediaProfile); err != nil {
		return nil, err
	}
	if err := u.validate.Struct(promptConfig); err != nil {
		return nil, err
	}

	// 3. Resolve the avatar pin. A new pick must be selectable now; a pin inherited from the active configuration is
	// kept as is, so a host keeps working if its avatar is later hidden or retired.
	configs, err := u.repo.GetConfigsByHostID(ctx, hostID)
	if err != nil {
		return nil, err
	}
	var active *domain.AIHostConfig
	for _, c := range configs {
		if c.Status == domain.ConfigStatusActive {
			active = c
			break
		}
	}
	pin := ""
	if active != nil {
		pin = active.AvatarCatalogID
	}
	if avatarCatalogID != nil {
		pin = strings.TrimSpace(*avatarCatalogID)
		if pin != "" {
			if _, err := uuid.Parse(pin); err != nil {
				return nil, ErrAvatarNotSelectable
			}
			suggested, ok, err := u.repo.AvatarCatalogSelectable(ctx, tenantID, pin)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, ErrAvatarNotSelectable
			}
			// Picking a different avatar re-suggests its voice, unless the client changed the voice itself in this save.
			// The voice stays changeable afterwards; it is only never left silently mismatched to a fresh pick.
			changedPin := active == nil || active.AvatarCatalogID != pin
			voiceUntouched := active == nil || mediaProfile.VoiceID == active.MediaProfile.VoiceID
			if changedPin && voiceUntouched && suggested != "" {
				mediaProfile.VoiceID = suggested
			}
		}
	}

	// 4. Create Draft Config
	config := &domain.AIHostConfig{
		ID:              uuid.New().String(),
		AIHostID:        hostID,
		TenantID:        tenantID,
		Status:          domain.ConfigStatusDraft, // ALWAYS draft initially
		MediaProfile:    mediaProfile,
		PromptConfig:    promptConfig,
		AvatarCatalogID: pin,
		CreatedBy:       createdBy,
		CreatedAt:       time.Now().UTC(),
		UpdatedAt:       time.Now().UTC(),
	}

	err = u.repo.CreateConfig(ctx, config)
	if err != nil {
		return nil, err
	}

	return config, nil
}

func (u *aiHostUsecase) GetConfigs(ctx context.Context, tenantID, hostID string) ([]*domain.AIHostConfig, error) {
	// Simplified auth check (in real app, usecase might not need to check tenantID again if middleware handles it, but good for defense-in-depth)
	configs, err := u.repo.GetConfigsByHostID(ctx, hostID)
	if err != nil {
		return nil, err
	}

	// Filter out configs that don't belong to the tenant (defense in depth)
	var filtered []*domain.AIHostConfig
	for _, c := range configs {
		if c.TenantID == tenantID {
			filtered = append(filtered, c)
		}
	}
	return filtered, nil
}

func (u *aiHostUsecase) GetActiveConfig(ctx context.Context, tenantID, hostID string) (*domain.AIHostConfig, error) {
	config, err := u.repo.GetActiveConfig(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if config == nil {
		return nil, errors.New("active config not found")
	}
	if config.TenantID != tenantID {
		return nil, ErrUnauthorizedConfig
	}
	return config, nil
}

func (u *aiHostUsecase) ApproveConfig(ctx context.Context, tenantID, hostID, configID string) error {
	config, err := u.repo.GetConfigByID(ctx, configID)
	if err != nil {
		return err
	}
	if config == nil {
		return errors.New("config not found")
	}
	if config.TenantID != tenantID || config.AIHostID != hostID {
		return ErrConfigMismatch
	}

	if config.Status != domain.ConfigStatusDraft {
		return ErrApproveRequiresDraft
	}

	return u.repo.UpdateConfigStatus(ctx, configID, domain.ConfigStatusApproved)
}

func (u *aiHostUsecase) ActivateConfig(ctx context.Context, tenantID, hostID, configID string) error {
	config, err := u.repo.GetConfigByID(ctx, configID)
	if err != nil {
		return err
	}
	if config == nil {
		return errors.New("config not found")
	}
	if config.TenantID != tenantID || config.AIHostID != hostID {
		return ErrConfigMismatch
	}

	if config.Status != domain.ConfigStatusApproved {
		return ErrActivateRequiresApproved
	}

	// Use transaction for atomic operation
	return u.repo.ActivateConfigTransaction(ctx, hostID, configID)
}
