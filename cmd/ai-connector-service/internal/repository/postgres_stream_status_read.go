package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// GetStreamStatus is the read-only business status lookup (P0-FB-021). It deliberately reads only
// stream_sessions by tenant and id: no host/config join, so archived or rotated configs cannot hide it.
func (r *postgresAIRuntimeControlRepository) GetStreamStatus(ctx context.Context, tenantID, streamSessionID string) (string, error) {
	var status string
	err := r.db.QueryRow(ctx, `SELECT status FROM stream_sessions WHERE tenant_id = $1 AND id = $2`, tenantID, streamSessionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read stream status: %w", err)
	}
	return status, nil
}
