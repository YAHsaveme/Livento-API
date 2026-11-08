package repository

import (
	"context"
	"fmt"
	"time"
)

// CountUnbroadcastPrepares counts prepares of the workspace whose stream never went live (stream-service leaves
// actual_start_at empty until then): claims still `starting` and touched since inFlightSince (any day, so they keep
// their capacity across the Vietnam midnight), plus provider sessions by started_at >= since (the Vietnam day start),
// which is written when the provider session starts and not by the claim's first created_at. A start that failed
// before a provider session existed does not count.
func (r *postgresAIRuntimeControlRepository) CountUnbroadcastPrepares(ctx context.Context, tenantID, excludeStreamSessionID string, since, inFlightSince time.Time) (int, error) {
	var n int
	err := r.db.QueryRow(ctx, `
		SELECT count(*)
		FROM ai_runtime_sessions a
		JOIN stream_sessions s ON s.id = a.stream_session_id AND s.tenant_id = a.tenant_id
		WHERE a.tenant_id = $1
		  AND a.stream_session_id <> $2
		  AND ((a.status = 'starting' AND a.updated_at >= $4)
		    OR (a.runtime_session_id IS NOT NULL AND a.started_at >= $3))
		  AND s.actual_start_at IS NULL`, tenantID, excludeStreamSessionID, since, inFlightSince).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count unbroadcast prepares: %w", err)
	}
	return n, nil
}
