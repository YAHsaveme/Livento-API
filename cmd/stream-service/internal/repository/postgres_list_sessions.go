package repository

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresStreamRepo) ListSessions(ctx context.Context, filter domain.ListSessionsFilter) ([]*domain.StreamSession, error) {
	args := []any{filter.TenantID}
	clauses := []string{"tenant_id = $1"}

	if filter.Status != "" {
		args = append(args, filter.Status)
		clauses = append(clauses, fmt.Sprintf("status = $%d", len(args)))
	}
	if filter.From != nil {
		args = append(args, filter.From.UTC())
		clauses = append(clauses, fmt.Sprintf("scheduled_start_at >= $%d", len(args)))
	}
	if filter.To != nil {
		args = append(args, filter.To.UTC())
		clauses = append(clauses, fmt.Sprintf("scheduled_start_at <= $%d", len(args)))
	}

	args = append(args, filter.Limit)
	limitPlaceholder := len(args)
	args = append(args, filter.Offset)
	offsetPlaceholder := len(args)

	query := fmt.Sprintf(`
		SELECT %s
		FROM stream_sessions
		WHERE %s
		ORDER BY scheduled_start_at ASC, priority DESC, created_at DESC
		LIMIT $%d OFFSET $%d`,
		sessionColumns,
		strings.Join(clauses, " AND "),
		limitPlaceholder,
		offsetPlaceholder,
	)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []*domain.StreamSession
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := r.hydrateSessionCasts(ctx, filter.TenantID, sessions); err != nil {
		return nil, err
	}
	return sessions, nil
}

func (r *postgresStreamRepo) UpdateSession(ctx context.Context, session *domain.StreamSession) error {
	metadataJSON, err := marshalMetadata(session.Metadata)
	if err != nil {
		return err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	query := `
		UPDATE stream_sessions
		SET ai_host_config_id = $1,
			title = $2,
			description = $3,
			platform_account_id = $4,
			auto_start = $5,
			priority = $6,
			scheduled_start_at = $7,
			scheduled_end_at = $8,
			metadata = $9,
			updated_by = $10,
			updated_at = $11
		WHERE tenant_id = $12 AND id = $13`

	tag, err := tx.Exec(ctx, query,
		session.AIHostConfigID,
		session.Title,
		session.Description,
		session.PlatformAccountID,
		session.AutoStart,
		session.Priority,
		session.ScheduledStartAt,
		nullableTime(session.ScheduledEndAt),
		metadataJSON,
		nullableString(session.UpdatedBy),
		session.UpdatedAt,
		session.TenantID,
		session.ID,
	)
	if err != nil {
		return facebookBindingViolation(err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrSessionNotFound
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stream_session_cast_members
		SET ai_host_config_id = $1, updated_at = $2
		WHERE tenant_id = $3 AND stream_session_id = $4 AND role = 'primary'`,
		session.AIHostConfigID, session.UpdatedAt, session.TenantID, session.ID,
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *postgresStreamRepo) TransitionSession(ctx context.Context, tenantID, sessionID string, allowedFrom []domain.StreamStatus, to domain.StreamStatus, patch domain.StatusPatch) (*domain.StreamSession, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	session, err := getSessionForUpdate(ctx, tx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if !statusAllowed(session.Status, allowedFrom) || !domain.CanTransition(session.Status, to) {
		return nil, fmt.Errorf("%w: %s -> %s", domain.ErrInvalidStatusTransition, session.Status, to)
	}

	updated, err := transitionLocked(ctx, tx, session, to, patch)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	cast, err := r.ListSessionCast(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	updated.Cast = cast
	return updated, nil
}

func (r *postgresStreamRepo) ClaimSessionsForPreparation(ctx context.Context, now time.Time, horizon time.Time, limit int) ([]*domain.StreamSession, error) {
	if limit <= 0 {
		limit = 50
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	query := fmt.Sprintf(`
		SELECT %s
		FROM stream_sessions
		WHERE status = $1
			AND auto_start = TRUE
			AND scheduled_start_at <= $2
			AND (scheduled_end_at IS NULL OR scheduled_end_at > $3)
		ORDER BY scheduled_start_at ASC, priority DESC
		LIMIT $4
		FOR UPDATE SKIP LOCKED`,
		sessionColumns,
	)

	now = now.UTC()
	rows, err := tx.Query(ctx, query, domain.StatusScheduled, horizon.UTC(), now, limit)
	if err != nil {
		return nil, err
	}

	var selected []*domain.StreamSession
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		selected = append(selected, session)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	updated := make([]*domain.StreamSession, 0, len(selected))
	for _, session := range selected {
		transitioned, err := transitionLocked(ctx, tx, session, domain.StatusPreparing, domain.StatusPatch{
			Reason:     "scheduled_start_due",
			OccurredAt: now.UTC(),
			Metadata: map[string]any{
				"scheduler": "stream-service",
			},
		})
		if err != nil {
			return nil, err
		}
		updated = append(updated, transitioned)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *postgresStreamRepo) ClaimStalePreparingSessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	return r.claimStaleSessions(ctx, domain.StatusPreparing, now, cutoff, "preparation_timeout", limit)
}

// A session left in ready keeps its media egress running to Facebook, so nothing may wait there forever.
func (r *postgresStreamRepo) ClaimStaleReadySessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	return r.claimStaleSessions(ctx, domain.StatusReady, now, cutoff, "ready_timeout", limit)
}

func (r *postgresStreamRepo) ClaimStaleEndingSessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	return r.claimStaleSessions(ctx, domain.StatusEnding, now, cutoff, "ending_timeout", limit)
}

func (r *postgresStreamRepo) claimStaleSessions(ctx context.Context, status domain.StreamStatus, now time.Time, cutoff time.Time, reason string, limit int) ([]*domain.StreamSession, error) {
	if limit <= 0 {
		limit = 50
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	query := fmt.Sprintf(`
		SELECT %s
		FROM stream_sessions
		WHERE status = $1
			AND updated_at <= $2
		ORDER BY updated_at ASC, priority DESC
		LIMIT $3
		FOR UPDATE SKIP LOCKED`,
		sessionColumns,
	)

	rows, err := tx.Query(ctx, query, status, cutoff.UTC(), limit)
	if err != nil {
		return nil, err
	}

	var selected []*domain.StreamSession
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		selected = append(selected, session)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	now = now.UTC()
	updated := make([]*domain.StreamSession, 0, len(selected))
	for _, session := range selected {
		transitioned, err := transitionLocked(ctx, tx, session, domain.StatusFailed, domain.StatusPatch{
			Reason:        reason,
			FailureReason: reason,
			ActualEndAt:   &now,
			OccurredAt:    now,
			Metadata: map[string]any{
				"scheduler":      "stream-service",
				"timeout_status": status,
			},
		})
		if err != nil {
			return nil, err
		}
		updated = append(updated, transitioned)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return updated, nil
}
