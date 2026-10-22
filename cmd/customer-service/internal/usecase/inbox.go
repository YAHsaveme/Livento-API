package usecase

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func (u *CustomerUsecase) ListInbox(ctx context.Context, tenant, user string, limit int, cursor string) (*domain.InboxPage, error) {
	if !validUUIDs(tenant, user) || limit < 1 || limit > 100 {
		return nil, domain.ErrInvalidInput
	}
	at, err := domain.ParseInboxCursor(cursor)
	if err != nil {
		return nil, err
	}
	repo, ok := u.repository.(domain.InboxRepository)
	if !ok {
		return nil, domain.ErrNotFound
	}
	return repo.ListInbox(ctx, tenant, user, limit, at)
}
func (u *CustomerUsecase) ReadInbox(ctx context.Context, tenant, user, id string) (*domain.InboxReadResult, error) {
	if !validUUIDs(tenant, user, id) {
		return nil, domain.ErrInvalidInput
	}
	repo, ok := u.repository.(domain.InboxRepository)
	if !ok {
		return nil, domain.ErrNotFound
	}
	return repo.ReadInbox(ctx, tenant, user, id)
}
