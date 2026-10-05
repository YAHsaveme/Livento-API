package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// ApplyTerminalEvidence implements domain.TerminalEvidenceApplier (P0-FB-019 step 3). The terminal
// record id in the status events is the idempotency key for a row that reached its terminal status
// through another path.
func (r *postgresStreamRepo) ApplyTerminalEvidence(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, bool, error) {
	recordID, _ := patch.Metadata["terminal_record_id"].(string)
	if recordID == "" {
		return nil, false, fmt.Errorf("%w: terminal_record_id is required", domain.ErrValidation)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	session, err := getSessionForUpdate(ctx, tx, tenantID, sessionID)
	if err != nil {
		return nil, false, err
	}
	readiness, err := loadRuntimeReadiness(ctx, tx, tenantID, sessionID, true)
	if err != nil {
		return nil, false, err
	}
	if err := loadFacebookReadiness(ctx, tx, session, &readiness, false); err != nil {
		return nil, false, err
	}
	if _, err := check(session.Status, readiness); !errors.Is(err, domain.ErrTerminalAlreadyConverged) {
		if err == nil {
			err = fmt.Errorf("%w: row is not at %s", domain.ErrInvalidStatusTransition, to)
		}
		return nil, false, err
	}
	var seen bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stream_session_status_events
		WHERE tenant_id = $1 AND session_id = $2 AND to_status = $3 AND metadata->>'terminal_record_id' = $4)`,
		tenantID, sessionID, string(to), recordID).Scan(&seen); err != nil {
		return nil, false, err
	}
	if seen {
		return session, false, nil
	}
	occurredAt := patch.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	if patch.ActualEndAt != nil && to != domain.StatusCanceled {
		session.ActualEndAt = normalizeTimePtr(patch.ActualEndAt)
	}
	if to == domain.StatusFailed && patch.FailureReason != "" {
		session.FailureReason = strings.TrimSpace(patch.FailureReason)
	}
	if to == domain.StatusCanceled && patch.CancellationReason != "" {
		session.CancellationReason = strings.TrimSpace(patch.CancellationReason)
	}
	session.UpdatedAt = occurredAt.UTC()
	eventMetadata, err := marshalMetadata(patch.Metadata)
	if err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE stream_sessions SET actual_end_at = $3, failure_reason = $4, cancellation_reason = $5, updated_at = $6
		WHERE tenant_id = $1 AND id = $2`, tenantID, sessionID, nullableTime(session.ActualEndAt),
		nullableString(session.FailureReason), nullableString(session.CancellationReason), session.UpdatedAt); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO stream_session_status_events (session_id, tenant_id, from_status, to_status, reason, actor_id, metadata, occurred_at)
		VALUES ($1, $2, $3, $3, $4, $5, $6, $7)`, sessionID, tenantID, string(to), nullableString(patch.Reason),
		nullableString(patch.ActorID), eventMetadata, occurredAt.UTC()); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	cast, err := r.ListSessionCast(ctx, tenantID, sessionID)
	if err != nil {
		return nil, false, err
	}
	session.Cast = cast
	return session, true, nil
}
