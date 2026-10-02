package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
	"time"
)

func scanSession(row scanner) (*domain.StreamSession, error) {
	var (
		aiHostConfigID       sql.NullString
		platformAccountID    sql.NullString
		platformConnectionID sql.NullString
		externalSessionID    sql.NullString
		status               string
		scheduledEndAt       sql.NullTime
		actualStartAt        sql.NullTime
		actualEndAt          sql.NullTime
		failureReason        sql.NullString
		cancellationReason   sql.NullString
		createKey            sql.NullString
		createHash           sql.NullString
		metadataJSON         []byte
		createdBy            sql.NullString
		updatedBy            sql.NullString
	)

	session := &domain.StreamSession{}
	err := row.Scan(
		&session.ID,
		&session.TenantID,
		&session.AIHostID,
		&aiHostConfigID,
		&session.Title,
		&session.Description,
		&session.Platform,
		&platformAccountID,
		&platformConnectionID,
		&externalSessionID,
		&status,
		&session.AutoStart,
		&session.Priority,
		&session.ScheduledStartAt,
		&scheduledEndAt,
		&actualStartAt,
		&actualEndAt,
		&failureReason,
		&cancellationReason,
		&metadataJSON,
		&createdBy,
		&updatedBy,
		&session.CreatedAt,
		&session.UpdatedAt,
		&createKey,
		&createHash,
	)
	if err != nil {
		return nil, err
	}

	session.AIHostConfigID = aiHostConfigID.String
	session.PlatformAccountID = platformAccountID.String
	session.PlatformConnectionID = platformConnectionID.String
	session.ExternalSessionID = externalSessionID.String
	session.Status = domain.StreamStatus(status)
	session.ScheduledEndAt = timePtrFromNull(scheduledEndAt)
	session.ActualStartAt = timePtrFromNull(actualStartAt)
	session.ActualEndAt = timePtrFromNull(actualEndAt)
	session.FailureReason = failureReason.String
	session.CancellationReason = cancellationReason.String
	session.CreatedBy = createdBy.String
	session.UpdatedBy = updatedBy.String
	session.CreateIdempotencyKey = createKey.String
	session.CreateRequestHash = createHash.String

	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &session.Metadata); err != nil {
			return nil, err
		}
	}
	return session, nil
}

func scanStatusEvent(row scanner) (*domain.StatusEvent, error) {
	var (
		fromStatus   sql.NullString
		reason       sql.NullString
		actorID      sql.NullString
		metadataJSON []byte
		toStatus     string
	)

	event := &domain.StatusEvent{}
	err := row.Scan(
		&event.ID,
		&event.SessionID,
		&event.TenantID,
		&fromStatus,
		&toStatus,
		&reason,
		&actorID,
		&metadataJSON,
		&event.OccurredAt,
	)
	if err != nil {
		return nil, err
	}

	event.FromStatus = domain.StreamStatus(fromStatus.String)
	event.ToStatus = domain.StreamStatus(toStatus)
	event.Reason = reason.String
	event.ActorID = actorID.String
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &event.Metadata); err != nil {
			return nil, err
		}
	}
	return event, nil
}

func getSessionForUpdate(ctx context.Context, tx pgx.Tx, tenantID, sessionID string) (*domain.StreamSession, error) {
	query := fmt.Sprintf("SELECT %s FROM stream_sessions WHERE tenant_id = $1 AND id = $2 FOR UPDATE", sessionColumns)
	session, err := scanSession(tx.QueryRow(ctx, query, tenantID, sessionID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrSessionNotFound
		}
		return nil, err
	}
	return session, nil
}

func transitionLocked(ctx context.Context, tx pgx.Tx, session *domain.StreamSession, to domain.StreamStatus, patch domain.StatusPatch) (*domain.StreamSession, error) {
	from := session.Status
	if !domain.CanTransition(from, to) {
		return nil, fmt.Errorf("%w: %s -> %s", domain.ErrInvalidStatusTransition, from, to)
	}

	occurredAt := patch.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}

	session.Status = to
	session.UpdatedAt = occurredAt.UTC()
	if actorID := strings.TrimSpace(patch.ActorID); actorID != "" {
		session.UpdatedBy = actorID
	}
	if patch.ExternalSessionID != "" {
		session.ExternalSessionID = strings.TrimSpace(patch.ExternalSessionID)
	}
	if patch.ActualStartAt != nil {
		session.ActualStartAt = normalizeTimePtr(patch.ActualStartAt)
	}
	if patch.ActualEndAt != nil {
		session.ActualEndAt = normalizeTimePtr(patch.ActualEndAt)
	}
	if patch.FailureReason != "" {
		session.FailureReason = strings.TrimSpace(patch.FailureReason)
	}
	if patch.CancellationReason != "" {
		session.CancellationReason = strings.TrimSpace(patch.CancellationReason)
	}

	sessionMetadataJSON, err := marshalMetadata(session.Metadata)
	if err != nil {
		return nil, err
	}
	eventMetadataJSON, err := marshalMetadata(patch.Metadata)
	if err != nil {
		return nil, err
	}

	updateQuery := `
		UPDATE stream_sessions
		SET status = $1,
			external_session_id = $2,
			actual_start_at = $3,
			actual_end_at = $4,
			failure_reason = $5,
			cancellation_reason = $6,
			metadata = $7,
			updated_by = $8,
			updated_at = $9
		WHERE tenant_id = $10 AND id = $11`

	tag, err := tx.Exec(ctx, updateQuery,
		session.Status,
		nullableString(session.ExternalSessionID),
		nullableTime(session.ActualStartAt),
		nullableTime(session.ActualEndAt),
		nullableString(session.FailureReason),
		nullableString(session.CancellationReason),
		sessionMetadataJSON,
		nullableString(session.UpdatedBy),
		session.UpdatedAt,
		session.TenantID,
		session.ID,
	)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrSessionNotFound
	}

	eventQuery := `
		INSERT INTO stream_session_status_events (
			session_id, tenant_id, from_status, to_status, reason, actor_id, metadata, occurred_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`

	_, err = tx.Exec(ctx, eventQuery,
		session.ID,
		session.TenantID,
		from,
		to,
		nullableString(patch.Reason),
		nullableString(patch.ActorID),
		eventMetadataJSON,
		occurredAt.UTC(),
	)
	if err != nil {
		return nil, err
	}

	return session, nil
}

func statusAllowed(status domain.StreamStatus, allowed []domain.StreamStatus) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, candidate := range allowed {
		if status == candidate {
			return true
		}
	}
	return false
}

func marshalMetadata(metadata map[string]any) ([]byte, error) {
	if len(metadata) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(metadata)
}

func nullableString(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC()
}

func normalizeTimePtr(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

func timePtrFromNull(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	utc := value.Time.UTC()
	return &utc
}
