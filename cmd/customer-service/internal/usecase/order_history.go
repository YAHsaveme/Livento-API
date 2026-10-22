package usecase

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type orderHistoryRepository interface {
	ListPaymentOrders(context.Context, string, string, int, int) ([]domain.PaymentOrder, error)
}

func (u *CustomerUsecase) ListPaymentOrders(ctx context.Context, tenantID, userID string, limit, offset int) ([]domain.PaymentOrder, error) {
	if !validUUIDs(tenantID, userID) || limit < 1 || limit > 100 || offset < 0 || offset > 100000 {
		return nil, domain.ErrInvalidInput
	}
	allowed, err := u.repository.CheckTenantMembership(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrForbidden
	}
	repo, ok := u.repository.(orderHistoryRepository)
	if !ok {
		return nil, domain.ErrNotFound
	}
	return repo.ListPaymentOrders(ctx, tenantID, userID, limit+1, offset)
}
