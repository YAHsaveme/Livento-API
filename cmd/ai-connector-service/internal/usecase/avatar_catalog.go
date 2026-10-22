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

func (u *avatarCatalogUsecase) ListVisible(ctx context.Context, tenantID string) ([]domain.AvatarCatalogPublic, error) {
	rows, err := u.repo.ListVisibleAvatarCatalog(ctx, strings.TrimSpace(tenantID))
	if err != nil {
		return nil, err
	}
	out := make([]domain.AvatarCatalogPublic, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Public())
	}
	return out, nil
}
