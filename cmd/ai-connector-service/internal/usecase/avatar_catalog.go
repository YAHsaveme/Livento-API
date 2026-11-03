package usecase

import (
	"context"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type avatarCatalogUsecase struct {
	repo          domain.AvatarCatalogRepository
	includeCustom bool
}

func NewAvatarCatalogUsecase(repo domain.AvatarCatalogRepository) domain.AvatarCatalogUsecase {
	return &avatarCatalogUsecase{repo: repo}
}

// NewAvatarCatalogUsecaseWithCustom lists a workspace's own BYOK avatars too (LIVENTO_BYOK_AVATAR_ENABLED). Without it they stay hidden.
func NewAvatarCatalogUsecaseWithCustom(repo domain.AvatarCatalogRepository, includeCustom bool) domain.AvatarCatalogUsecase {
	return &avatarCatalogUsecase{repo: repo, includeCustom: includeCustom}
}

func (u *avatarCatalogUsecase) ListVisible(ctx context.Context, tenantID string) ([]domain.AvatarCatalogPublic, error) {
	rows, err := u.repo.ListVisibleAvatarCatalog(ctx, strings.TrimSpace(tenantID))
	if err != nil {
		return nil, err
	}
	out := make([]domain.AvatarCatalogPublic, 0, len(rows))
	for _, row := range rows {
		if row.ConnectionID != "" && !u.includeCustom {
			continue
		}
		out = append(out, row.Public())
	}
	return out, nil
}
