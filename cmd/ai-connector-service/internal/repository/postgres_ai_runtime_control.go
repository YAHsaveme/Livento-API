package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"time"
)

const aiRuntimeSessionColumns = `
	id,
	tenant_id,
	stream_session_id,
	ai_host_id,
	ai_host_config_id,
	runtime_avatar_mapping_id,
	runtime_avatar_id,
	runtime_session_id,
	idempotency_key,
	request_hash,
	status,
	mode,
	livekit_url,
	last_error,
	metadata,
	created_by,
	started_at,
	stopped_at,
	created_at,
	updated_at`

const aiRuntimeAvatarColumns = `
	id,
	tenant_id,
	ai_host_id,
	ai_host_config_id,
	runtime_avatar_id,
	scope,
	ref_photo_url,
	voice,
	status,
	created_by,
	created_at,
	updated_at,
	deleted_at`

type postgresAIRuntimeControlRepository struct {
	db *pgxpool.Pool
}

func NewPostgresAIRuntimeControlRepository(db *pgxpool.Pool) *postgresAIRuntimeControlRepository {
	return &postgresAIRuntimeControlRepository{db: db}
}

func (r *postgresAIRuntimeControlRepository) GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error) {
	var binding domain.AIRuntimeStreamBinding
	var primaryConfigStatus string
	var connectedAccountID, externalSessionID sql.NullString
	err := r.db.QueryRow(ctx, `
		SELECT
			h.name,
			s.tenant_id,
			s.id,
			s.catalog_preparation_mode,
			s.ai_host_id,
			s.ai_host_config_id,
			s.status,
			c.status,
			s.scheduled_start_at,
			s.scheduled_end_at,
			s.platform,
			s.platform_account_id,
			s.external_session_id
		FROM stream_sessions s
		JOIN ai_hosts h
		  ON h.id = s.ai_host_id
		 AND h.tenant_id = s.tenant_id
		JOIN ai_host_configs c
		  ON c.id = s.ai_host_config_id
		 AND c.ai_host_id = s.ai_host_id
		 AND c.tenant_id = s.tenant_id
		WHERE s.tenant_id = $1
		  AND s.id = $2
	`, tenantID, streamSessionID).Scan(
		&binding.HostName,
		&binding.TenantID,
		&binding.StreamSessionID,
		&binding.CatalogPreparationMode,
		&binding.AIHostID,
		&binding.AIHostConfigID,
		&binding.StreamStatus,
		&primaryConfigStatus,
		&binding.ScheduledStart,
		&binding.ScheduledEnd,
		&binding.Platform,
		&connectedAccountID,
		&externalSessionID,
	)
	if connectedAccountID.Valid {
		binding.ConnectedAccountID = connectedAccountID.String
	}
	if externalSessionID.Valid {
		binding.ExternalSessionID = externalSessionID.String
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get AI runtime stream binding: %w", err)
	}
	if primaryConfigStatus != "active" {
		return nil, fmt.Errorf("%w: primary AI host config must be active", domain.ErrAIRuntimeInvalidTransition)
	}
	rows, err := r.db.Query(ctx, `
		SELECT m.ai_host_id, m.ai_host_config_id, m.role, m.position, c.status, COALESCE(m.avatar_catalog_id::text, ''), COALESCE(m.voice_id, ''), h.name
		FROM stream_session_cast_members m
		JOIN ai_hosts h
		  ON h.id = m.ai_host_id
		 AND h.tenant_id = m.tenant_id
		JOIN ai_host_configs c
		  ON c.id = m.ai_host_config_id
		 AND c.ai_host_id = m.ai_host_id
		 AND c.tenant_id = m.tenant_id
		WHERE m.tenant_id = $1 AND m.stream_session_id = $2
		ORDER BY m.position ASC`, tenantID, streamSessionID)
	if err != nil {
		return nil, fmt.Errorf("list AI runtime stream cast: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var member domain.AIRuntimeCastMember
		var configStatus string
		if err := rows.Scan(&member.AIHostID, &member.AIHostConfigID, &member.Role, &member.Position, &configStatus, &member.AvatarCatalogID, &member.VoiceID, &member.HostName); err != nil {
			return nil, fmt.Errorf("scan AI runtime stream cast: %w", err)
		}
		if configStatus != "active" {
			return nil, fmt.Errorf("%w: every cast AI host config must be active", domain.ErrAIRuntimeInvalidTransition)
		}
		binding.Cast = append(binding.Cast, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list AI runtime stream cast: %w", err)
	}
	if len(binding.Cast) == 0 {
		binding.Cast = []domain.AIRuntimeCastMember{{
			HostName:       binding.HostName,
			AIHostID:       binding.AIHostID,
			AIHostConfigID: binding.AIHostConfigID,
			Role:           "primary",
			Position:       0,
		}}
	}
	return &binding, nil
}

func (r *postgresAIRuntimeControlRepository) ClaimRuntimeSession(ctx context.Context, session *domain.AIRuntimeSession) (*domain.AIRuntimeSessionClaim, error) {
	if session == nil {
		return nil, fmt.Errorf("AI runtime session is required")
	}
	metadata, err := json.Marshal(emptyMapIfNil(session.Metadata))
	if err != nil {
		return nil, fmt.Errorf("marshal AI runtime session metadata: %w", err)
	}

	row := r.db.QueryRow(ctx, `
		INSERT INTO ai_runtime_sessions (
			tenant_id,
			stream_session_id,
			ai_host_id,
			ai_host_config_id,
			runtime_avatar_mapping_id,
			runtime_avatar_id,
			idempotency_key,
			request_hash,
			status,
			metadata,
			created_by
		)
		VALUES (
			$1, $2, $3, $4, NULLIF($5, '')::uuid, NULLIF($6, ''),
			$7, $8, 'starting', $9::jsonb, NULLIF($10, '')
		)
		ON CONFLICT DO NOTHING
		RETURNING `+aiRuntimeSessionColumns,
		session.TenantID,
		session.StreamSessionID,
		session.AIHostID,
		session.AIHostConfigID,
		session.RuntimeAvatarMappingID,
		session.RuntimeAvatarID,
		session.IdempotencyKey,
		session.RequestHash,
		metadata,
		session.CreatedBy,
	)
	inserted, err := scanAIRuntimeSession(row)
	if err == nil {
		return &domain.AIRuntimeSessionClaim{Session: inserted, Acquired: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("claim AI runtime session: %w", err)
	}

	existing, err := r.getRuntimeSessionByStreamOrKey(ctx, session.TenantID, session.StreamSessionID, session.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	claim := &domain.AIRuntimeSessionClaim{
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

func (r *postgresAIRuntimeControlRepository) CompleteRuntimeSessionStart(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
	completion domain.AIRuntimeSessionStartCompletion,
) (*domain.AIRuntimeSession, error) {
	metadataPatch, err := json.Marshal(emptyMapIfNil(completion.MetadataPatch))
	if err != nil {
		return nil, fmt.Errorf("marshal AI runtime start metadata: %w", err)
	}
	row := r.db.QueryRow(ctx, `
		UPDATE ai_runtime_sessions
		SET runtime_session_id = $3,
		    mode = NULLIF($4, ''),
		    livekit_url = NULLIF($5, ''),
		    status = 'active',
		    last_error = NULL,
		    metadata = metadata || $6::jsonb,
		    started_at = $7,
		    stopped_at = NULL
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		  AND status = 'starting'
		RETURNING `+aiRuntimeSessionColumns,
		tenantID,
		streamSessionID,
		completion.RuntimeSessionID,
		completion.Mode,
		completion.LiveKitURL,
		metadataPatch,
		completion.StartedAt,
	)
	session, err := scanAIRuntimeSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	if err != nil {
		return nil, fmt.Errorf("complete AI runtime session start: %w", err)
	}
	return session, nil
}

func (r *postgresAIRuntimeControlRepository) MarkRuntimeSessionStatus(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
	status string,
	lastError string,
	occurredAt time.Time,
) (*domain.AIRuntimeSession, error) {
	row := r.db.QueryRow(ctx, `
		UPDATE ai_runtime_sessions
		SET status = $3,
		    last_error = NULLIF($4, ''),
		    stopped_at = CASE
		        WHEN $3 IN ('stopped', 'failed') THEN $5
		        ELSE stopped_at
		    END
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		  AND status = CASE $3
		      WHEN 'starting' THEN 'failed'
		      WHEN 'stopping' THEN 'active'
		      WHEN 'stopped' THEN 'stopping'
		      WHEN 'active' THEN 'stopping'
		      WHEN 'failed' THEN 'starting'
		      ELSE '__invalid__'
		  END
		RETURNING `+aiRuntimeSessionColumns,
		tenantID,
		streamSessionID,
		status,
		lastError,
		occurredAt,
	)
	session, err := scanAIRuntimeSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		// A compare-and-swap transition prevents concurrent retry/stop calls
		// from creating duplicate provider side effects.
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	if err != nil {
		return nil, fmt.Errorf("mark AI runtime session status: %w", err)
	}
	return session, nil
}

func (r *postgresAIRuntimeControlRepository) GetRuntimeSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE tenant_id = $1
		  AND stream_session_id = $2
	`, tenantID, streamSessionID)
	session, err := scanAIRuntimeSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get AI runtime session: %w", err)
	}
	return session, nil
}
