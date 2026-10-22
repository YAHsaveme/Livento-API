package usecase

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type workspaceExporter interface {
	ExportWorkspace(context.Context, string, string, string, string) (domain.ExportPage, error)
}

func (u *CustomerUsecase) ExportWorkspace(ctx context.Context, tenantID, userID, resource, after string) (domain.ExportPage, error) {
	if !validUUIDs(tenantID, userID) || (after != "" && !validUUIDs(after)) {
		return domain.ExportPage{}, domain.ErrInvalidInput
	}
	repo, ok := u.repository.(workspaceExporter)
	if !ok {
		return domain.ExportPage{}, domain.ErrNotFound
	}
	return repo.ExportWorkspace(ctx, tenantID, userID, resource, after)
}
