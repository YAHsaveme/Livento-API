package repository

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

type TenantAccessRepository struct {
	db *pgxpool.Pool
}

func NewTenantAccessRepository(db *pgxpool.Pool) *TenantAccessRepository {
	return &TenantAccessRepository{db: db}
}

func (r *TenantAccessRepository) UserHasTenantAccess(ctx context.Context, userID, tenantID string) (bool, error) {
	userID = strings.TrimSpace(userID)
	tenantID = strings.TrimSpace(tenantID)
	if r == nil || r.db == nil || userID == "" || tenantID == "" {
		return false, nil
	}

	var allowed bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM tenant_members
			WHERE tenant_id = $1 AND user_id = $2
		)`,
		tenantID,
		userID,
	).Scan(&allowed)
	return allowed, err
}
