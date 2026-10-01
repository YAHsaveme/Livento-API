package repository

import (
	"context"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Durable egress ledger (migration 000046, table session_egress_ledger). See usecase/egress_guard.go.

func (r *postgresStreamRepo) RecordEgressStarted(ctx context.Context, tenantID, sessionID, egressID string) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO session_egress_ledger (tenant_id, stream_session_id, egress_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, stream_session_id, egress_id) DO UPDATE
		SET state = CASE WHEN session_egress_ledger.state = 'stopped' THEN 'started' ELSE session_egress_ledger.state END,
		    next_attempt_at = CASE WHEN session_egress_ledger.state = 'stopped' THEN now() ELSE session_egress_ledger.next_attempt_at END`,
		tenantID, sessionID, egressID)
	return err
}

func (r *postgresStreamRepo) ActiveEgressRecords(ctx context.Context, tenantID, sessionID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT egress_id FROM session_egress_ledger
		WHERE tenant_id = $1 AND stream_session_id = $2 AND state <> 'stopped' ORDER BY created_at, egress_id`, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *postgresStreamRepo) MarkEgressStopped(ctx context.Context, tenantID, sessionID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE session_egress_ledger SET state = 'stopped', last_error = '', updated_at = now()
		WHERE tenant_id = $1 AND stream_session_id = $2 AND state <> 'stopped'`, tenantID, sessionID)
	return err
}

// MarkEgressStopPending doubles the delay after every failure (30 s, 60 s, ... capped at 10 min).
func (r *postgresStreamRepo) MarkEgressStopPending(ctx context.Context, tenantID, sessionID, lastError string) error {
	if len(lastError) > 500 {
		lastError = lastError[:500]
	}
	_, err := r.db.Exec(ctx, `
		UPDATE session_egress_ledger
		SET state = 'stop_pending', attempts = attempts + 1, last_error = $3, updated_at = now(),
		    next_attempt_at = now() + LEAST(interval '30 seconds' * power(2, LEAST(attempts, 5)), interval '10 minutes')
		WHERE tenant_id = $1 AND stream_session_id = $2 AND state <> 'stopped'`, tenantID, sessionID, lastError)
	return err
}

// ListTerminalEgressToReconcile skips sessions that became terminal in the last 10 s so it does not
// race the inline cleanup of the transition that is committing them.
func (r *postgresStreamRepo) ListTerminalEgressToReconcile(ctx context.Context, now time.Time, limit int) ([]domain.EgressCleanupItem, error) {
	rows, err := r.db.Query(ctx, `
		SELECT l.tenant_id::text, l.stream_session_id::text
		FROM session_egress_ledger l
		JOIN stream_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.stream_session_id
		WHERE l.state <> 'stopped' AND l.next_attempt_at <= $1
		  AND s.status IN ('ended', 'failed', 'canceled') AND s.updated_at <= $1 - interval '10 seconds'
		GROUP BY l.tenant_id, l.stream_session_id
		ORDER BY min(l.next_attempt_at), l.stream_session_id
		LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.EgressCleanupItem
	for rows.Next() {
		var item domain.EgressCleanupItem
		if err := rows.Scan(&item.TenantID, &item.SessionID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
