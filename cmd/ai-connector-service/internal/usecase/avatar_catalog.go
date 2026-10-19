package usecase

import (
	"context"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type avatarCatalogUsecase struct {
	repo domain.AvatarCatalogRepository
}

func NewAvatarCatalogUsecase(repo domain.AvatarCatalogRepository) domain.AvatarCatalogUsecase {
	return &avatarCatalogUsecase{repo: repo}
}

func (u *avatarCatalogUsecase) ListActive(ctx context.Context, tenantID string) ([]*domain.AvatarCatalog, error) {
	return u.repo.ListEligibleActiveAvatarCatalog(ctx, strings.TrimSpace(tenantID))
}
