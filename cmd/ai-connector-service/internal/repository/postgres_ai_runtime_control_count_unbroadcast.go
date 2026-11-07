package repository

import (
	"context"
	"fmt"
	"time"
)

// CountUnbroadcastPrepares counts provider sessions the workspace started since `since` whose stream never went live
// (stream-service leaves actual_start_at empty until then). A start that failed before a provider session existed
// has no runtime_session_id and does not count.
func (r *postgresAIRuntimeControlRepository) CountUnbroadcastPrepares(ctx context.Context, tenantID, excludeStreamSessionID string, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRow(ctx, `
		SELECT count(*)
		FROM ai_runtime_sessions a
		JOIN stream_sessions s ON s.id = a.stream_session_id AND s.tenant_id = a.tenant_id
		WHERE a.tenant_id = $1
		  AND a.stream_session_id <> $2
		  AND a.created_at >= $3
		  AND a.runtime_session_id IS NOT NULL
		  AND s.actual_start_at IS NULL`, tenantID, excludeStreamSessionID, since).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count unbroadcast prepares: %w", err)
	}
	return n, nil
}
