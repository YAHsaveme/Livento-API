package repository

import (
	"context"
	"github.com/livento/livento/pkg/safeerr"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Durable egress ledger (migration 000046, table session_egress_ledger; see usecase/egress_guard.go).
// The table has FORCEd tenant RLS: every method runs in a transaction that sets app.current_tenant,
// so it works as the table owner and as a non-owner role, and one tenant's call can neither read
// nor change another tenant's rows. The reconciler's cross-tenant list is the definer function
// p0_egress_due_v1. All times are database times.

const intentPrefix = "pending:"

func (r *postgresStreamRepo) ledgerTx(ctx context.Context, tenantID string, fn func(tx pgx.Tx) error) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenantID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RecordEgressIntent writes the row that exists BEFORE LiveKit is called.
func (r *postgresStreamRepo) RecordEgressIntent(ctx context.Context, tenantID, sessionID, intentID, roomName string) error {
	return r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO session_egress_ledger (tenant_id, stream_session_id, egress_id, room_name, state)
			VALUES ($1, $2, $3, $4, 'starting') ON CONFLICT DO NOTHING`, tenantID, sessionID, intentPrefix+intentID, roomName)
		return err
	})
}

// ResolveEgressIntent closes the intent row once the real row (or a clean failure) is known.
func (r *postgresStreamRepo) ResolveEgressIntent(ctx context.Context, tenantID, sessionID, intentID string) error {
	return r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE session_egress_ledger SET state = 'stopped', updated_at = now()
			WHERE tenant_id = $1 AND stream_session_id = $2 AND egress_id = $3`, tenantID, sessionID, intentPrefix+intentID)
		return err
	})
}

func (r *postgresStreamRepo) RecordEgressStarted(ctx context.Context, tenantID, sessionID, egressID, roomName string) error {
	return r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO session_egress_ledger (tenant_id, stream_session_id, egress_id, room_name)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (tenant_id, stream_session_id, egress_id) DO UPDATE
			SET room_name = CASE WHEN session_egress_ledger.room_name = '' THEN EXCLUDED.room_name ELSE session_egress_ledger.room_name END,
			    state = CASE WHEN session_egress_ledger.state = 'stopped' THEN 'started' ELSE session_egress_ledger.state END,
			    next_attempt_at = CASE WHEN session_egress_ledger.state = 'stopped' THEN now() ELSE session_egress_ledger.next_attempt_at END`,
			tenantID, sessionID, egressID, roomName)
		return err
	})
}

func (r *postgresStreamRepo) ActiveEgressRecords(ctx context.Context, tenantID, sessionID string) ([]domain.EgressRecord, error) {
	var out []domain.EgressRecord
	err := r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT egress_id, room_name FROM session_egress_ledger
			WHERE tenant_id = $1 AND stream_session_id = $2 AND state <> 'stopped' ORDER BY created_at, egress_id`, tenantID, sessionID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rec domain.EgressRecord
			if err := rows.Scan(&rec.EgressID, &rec.RoomName); err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// MarkEgressStopped closes the open rows of one stored room (egress was seen and stopped there).
func (r *postgresStreamRepo) MarkEgressStopped(ctx context.Context, tenantID, sessionID, roomName string) error {
	return r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE session_egress_ledger SET state = 'stopped', last_error = '', updated_at = now()
			WHERE tenant_id = $1 AND stream_session_id = $2 AND room_name = $3 AND state <> 'stopped'`, tenantID, sessionID, roomName)
		return err
	})
}

// SettleEgressRecords handles a cleanup whose LiveKit listing of ONE stored room was empty. One empty
// listing proves nothing (eventual consistency, an egress whose start response was lost), so rows
// close only when the session is terminal AND the row is older than the settle delay; every other row
// is re-checked after the delay. Rows without a stored room (roomName "") never close on an empty
// listing: the room they would have to be listed in is unknown.
func (r *postgresStreamRepo) SettleEgressRecords(ctx context.Context, tenantID, sessionID, roomName string, settle time.Duration) error {
	return r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		if roomName != "" {
			if _, err := tx.Exec(ctx, `
				UPDATE session_egress_ledger l SET state = 'stopped', last_error = '', updated_at = now()
				WHERE l.tenant_id = $1 AND l.stream_session_id = $2 AND l.room_name = $4 AND l.state <> 'stopped'
				  AND l.created_at <= now() - $3 * interval '1 second'
				  AND EXISTS (SELECT 1 FROM stream_sessions s WHERE s.tenant_id = l.tenant_id AND s.id = l.stream_session_id
				              AND s.status IN ('ended', 'failed', 'canceled'))`, tenantID, sessionID, settle.Seconds(), roomName); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			UPDATE session_egress_ledger SET next_attempt_at = now() + $3 * interval '1 second', updated_at = now()
			WHERE tenant_id = $1 AND stream_session_id = $2 AND room_name = $4 AND state <> 'stopped'`, tenantID, sessionID, settle.Seconds(), roomName)
		return err
	})
}

// MarkEgressStopPending doubles the delay after every failure (30 s, 60 s, ... capped at 10 min).
func (r *postgresStreamRepo) MarkEgressStopPending(ctx context.Context, tenantID, sessionID, lastError string) error {
	lastError = safeerr.Redact(lastError, 500) // belt and braces: no caller can persist a raw provider error
	return r.ledgerTx(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE session_egress_ledger
			SET state = 'stop_pending', attempts = attempts + 1, last_error = $3, updated_at = now(),
			    next_attempt_at = now() + LEAST(interval '30 seconds' * power(2, LEAST(attempts, 5)), interval '10 minutes')
			WHERE tenant_id = $1 AND stream_session_id = $2 AND state <> 'stopped'`, tenantID, sessionID, lastError)
		return err
	})
}

func truncateRunes(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// ListTerminalEgressToReconcile reads through the scoped definer function p0_egress_due_v1 (due rows of
// terminal sessions, database time, EXECUTE granted only to the worker role). `now` is not used: due
// and backoff times are all database time.
func (r *postgresStreamRepo) ListTerminalEgressToReconcile(ctx context.Context, _ time.Time, limit int) ([]domain.EgressCleanupItem, error) {
	rows, err := r.db.Query(ctx, `SELECT tenant_id::text, session_id::text FROM p0_egress_due_v1($1)`, limit)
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
