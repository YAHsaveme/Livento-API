package repository

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func (r *PostgresRepository) ListPaymentOrders(ctx context.Context, tenantID, userID string, limit, offset int) ([]domain.PaymentOrder, error) {
	rows, err := r.db.Query(ctx, `SELECT `+orderColumns+` FROM payment_orders po JOIN service_plans sp ON sp.id=po.plan_id
 WHERE po.tenant_id=$1 AND EXISTS(SELECT 1 FROM tenant_members tm WHERE tm.tenant_id=po.tenant_id AND tm.user_id=$2)
 ORDER BY po.created_at DESC,po.id DESC LIMIT $3 OFFSET $4`, tenantID, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.PaymentOrder{}
	for rows.Next() {
		item, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *item)
	}
	return out, rows.Err()
}
