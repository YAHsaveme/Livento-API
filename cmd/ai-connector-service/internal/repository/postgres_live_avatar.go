package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const liveAvatarSessionColumns = `
	id,
	tenant_id,
	stream_session_id,
	ai_host_id,
	ai_host_config_id,
	provider_session_id,
	provider_avatar_id,
	mode,
	transport,
	is_sandbox,
	idempotency_key,
	request_hash,
	status,
	connection_state,
	last_event_type,
	last_event_at,
	last_error,
	metadata,
	created_by,
	started_at,
	stopped_at,
	created_at,
	updated_at`

func (r *postgresAIRuntimeControlRepository) GetLiveAvatarStreamBinding(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
) (*domain.AIRuntimeStreamBinding, error) {
	return r.GetStreamBinding(ctx, tenantID, streamSessionID)
}

func (r *postgresAIRuntimeControlRepository) ClaimLiveAvatarSession(
	ctx context.Context,
	session *domain.LiveAvatarSession,
) (*domain.LiveAvatarSessionClaim, error) {
	if session == nil {
		return nil, errors.New("LiveAvatar session is required")
	}
	metadata, err := json.Marshal(emptyMapIfNil(session.Metadata))
	if err != nil {
		return nil, fmt.Errorf("marshal LiveAvatar session metadata: %w", err)
	}

	row := r.db.QueryRow(ctx, `
		INSERT INTO liveavatar_sessions (
			tenant_id,
			stream_session_id,
			ai_host_id,
			ai_host_config_id,
			provider_avatar_id,
			mode,
			transport,
			is_sandbox,
			idempotency_key,
			request_hash,
			status,
			connection_state,
			metadata,
			created_by
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
			'starting', 'connecting', $11::jsonb, NULLIF($12, '')
		)
		ON CONFLICT DO NOTHING
		RETURNING `+liveAvatarSessionColumns,
		session.TenantID,
		session.StreamSessionID,
		session.AIHostID,
		session.AIHostConfigID,
		session.ProviderAvatarID,
		session.Mode,
		session.Transport,
		session.IsSandbox,
		session.IdempotencyKey,
		session.RequestHash,
		metadata,
		session.CreatedBy,
	)
	inserted, err := scanLiveAvatarSession(row)
	if err == nil {
		return &domain.LiveAvatarSessionClaim{Session: inserted, Acquired: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("claim LiveAvatar session: %w", err)
	}

	existing, err := r.getLiveAvatarSessionByActiveStreamOrKey(
		ctx,
		session.TenantID,
		session.StreamSessionID,
		session.IdempotencyKey,
	)
	if err != nil {
		return nil, err
	}
	claim := &domain.LiveAvatarSessionClaim{
		Session:   existing,
		Duplicate: true,
	}
	if existing.RequestHash != session.RequestHash ||
		existing.StreamSessionID != session.StreamSessionID ||
		existing.IdempotencyKey != session.IdempotencyKey {
		claim.Conflict = true
	}
	return claim, nil
}

func (r *postgresAIRuntimeControlRepository) CompleteLiveAvatarSessionStart(
	ctx context.Context,
	tenantID string,
	sessionID string,
	completion domain.LiveAvatarSessionStartCompletion,
) (*domain.LiveAvatarSession, error) {
	row := r.db.QueryRow(ctx, `
		UPDATE liveavatar_sessions
		SET provider_session_id = $3,
		    status = 'active',
		    connection_state = 'connected',
		    last_error = NULL,
		    started_at = $4,
		    stopped_at = NULL
		WHERE tenant_id = $1
		  AND id = $2
		  AND status = 'starting'
		RETURNING `+liveAvatarSessionColumns,
		tenantID,
		sessionID,
		completion.ProviderSessionID,
		completion.StartedAt,
	)
	session, err := scanLiveAvatarSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrLiveAvatarInvalidTransition
	}
	if err != nil {
		return nil, fmt.Errorf("complete LiveAvatar session start: %w", err)
	}
	return session, nil
}

func (r *postgresAIRuntimeControlRepository) MarkLiveAvatarSessionStatus(
	ctx context.Context,
	tenantID string,
	sessionID string,
	status string,
	connectionState string,
	lastError string,
	occurredAt time.Time,
) (*domain.LiveAvatarSession, error) {
	row := r.db.QueryRow(ctx, `
		UPDATE liveavatar_sessions
		SET status = $3,
		    connection_state = $4,
		    last_error = NULLIF($5, ''),
		    stopped_at = CASE
		        WHEN $3 IN ('stopped', 'failed') THEN $6
		        ELSE stopped_at
		    END
		WHERE tenant_id = $1
		  AND id = $2
		  AND (
		      ($3 = 'active' AND status = 'starting') OR
		      ($3 = 'stopping' AND status = 'active') OR
		      ($3 = 'stopped' AND status IN ('active', 'stopping')) OR
		      ($3 = 'failed' AND status IN ('starting', 'active', 'stopping'))
		  )
		RETURNING `+liveAvatarSessionColumns,
		tenantID,
		sessionID,
		status,
		connectionState,
		lastError,
		occurredAt,
	)
	session, err := scanLiveAvatarSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		existing, getErr := r.getLiveAvatarSessionByID(ctx, tenantID, sessionID)
		if getErr == nil && existing.Status == status {
			return existing, nil
		}
		return nil, domain.ErrLiveAvatarInvalidTransition
	}
	if err != nil {
		return nil, fmt.Errorf("mark LiveAvatar session status: %w", err)
	}
	return session, nil
}

func (r *postgresAIRuntimeControlRepository) UpdateLiveAvatarSessionEvent(
	ctx context.Context,
	tenantID string,
	sessionID string,
	eventType string,
	connectionState string,
	occurredAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE liveavatar_sessions
		SET last_event_type = NULLIF($3, ''),
		    last_event_at = $5,
		    connection_state = CASE
		        WHEN NULLIF($4, '') IS NULL THEN connection_state
		        ELSE $4
		    END,
		    status = CASE
		        WHEN $4 = 'closed' AND status IN ('active', 'stopping') THEN 'stopped'
		        WHEN $4 = 'failed' AND status IN ('starting', 'active', 'stopping') THEN 'failed'
		        ELSE status
		    END,
		    stopped_at = CASE
		        WHEN $4 IN ('closed', 'failed') AND status IN ('starting', 'active', 'stopping') THEN $5
		        ELSE stopped_at
		    END
		WHERE tenant_id = $1
		  AND id = $2
	`, tenantID, sessionID, eventType, connectionState, occurredAt)
	if err != nil {
		return fmt.Errorf("update LiveAvatar session event: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrLiveAvatarSessionNotFound
	}
	return nil
}

func (r *postgresAIRuntimeControlRepository) GetLiveAvatarSession(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
) (*domain.LiveAvatarSession, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+liveAvatarSessionColumns+`
		FROM liveavatar_sessions
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		ORDER BY created_at DESC
		LIMIT 1
	`, tenantID, streamSessionID)
	session, err := scanLiveAvatarSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrLiveAvatarSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get LiveAvatar session: %w", err)
	}
	return session, nil
}

func (r *postgresAIRuntimeControlRepository) getLiveAvatarSessionByActiveStreamOrKey(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
	idempotencyKey string,
) (*domain.LiveAvatarSession, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+liveAvatarSessionColumns+`
		FROM liveavatar_sessions
		WHERE tenant_id = $1
		  AND (
		      idempotency_key = $3 OR
		      (stream_session_id = $2 AND status IN ('starting', 'active', 'stopping'))
		  )
		ORDER BY CASE WHEN idempotency_key = $3 THEN 0 ELSE 1 END, created_at DESC
		LIMIT 1
	`, tenantID, streamSessionID, idempotencyKey)
	session, err := scanLiveAvatarSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrLiveAvatarSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get claimed LiveAvatar session: %w", err)
	}
	return session, nil
}

func (r *postgresAIRuntimeControlRepository) getLiveAvatarSessionByID(
	ctx context.Context,
	tenantID string,
	sessionID string,
) (*domain.LiveAvatarSession, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+liveAvatarSessionColumns+`
		FROM liveavatar_sessions
		WHERE tenant_id = $1
		  AND id = $2
	`, tenantID, sessionID)
	session, err := scanLiveAvatarSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrLiveAvatarSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get LiveAvatar session by id: %w", err)
	}
	return session, nil
}

func scanLiveAvatarSession(row rowScanner) (*domain.LiveAvatarSession, error) {
	var session domain.LiveAvatarSession
	var providerSessionID *string
	var lastEventType *string
	var lastEventAt *time.Time
	var lastError *string
	var createdBy *string
	var metadata []byte
	err := row.Scan(
		&session.ID,
		&session.TenantID,
		&session.StreamSessionID,
		&session.AIHostID,
		&session.AIHostConfigID,
		&providerSessionID,
		&session.ProviderAvatarID,
		&session.Mode,
		&session.Transport,
		&session.IsSandbox,
		&session.IdempotencyKey,
		&session.RequestHash,
		&session.Status,
		&session.ConnectionState,
		&lastEventType,
		&lastEventAt,
		&lastError,
		&metadata,
		&createdBy,
		&session.StartedAt,
		&session.StoppedAt,
		&session.CreatedAt,
		&session.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	session.ProviderSessionID = stringValue(providerSessionID)
	session.LastEventType = stringValue(lastEventType)
	session.LastEventAt = lastEventAt
	session.LastError = stringValue(lastError)
	session.CreatedBy = stringValue(createdBy)
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &session.Metadata); err != nil {
			return nil, fmt.Errorf("decode LiveAvatar session metadata: %w", err)
		}
	}
	return &session, nil
}
