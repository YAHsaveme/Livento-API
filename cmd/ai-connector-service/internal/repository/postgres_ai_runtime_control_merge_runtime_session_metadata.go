package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"time"
)

func (r *postgresAIRuntimeControlRepository) MergeRuntimeSessionMetadata(
	ctx context.Context,
	tenantID,
	streamSessionID string,
	patch map[string]any,
) (*domain.AIRuntimeSession, error) {
	metadata, err := json.Marshal(emptyMapIfNil(patch))
	if err != nil {
		return nil, fmt.Errorf("marshal AI runtime metadata patch: %w", err)
	}
	row := r.db.QueryRow(ctx, `
		UPDATE ai_runtime_sessions
		SET metadata = metadata || $3::jsonb
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		RETURNING `+aiRuntimeSessionColumns,
		tenantID,
		streamSessionID,
		metadata,
	)
	session, err := scanAIRuntimeSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("merge AI runtime session metadata: %w", err)
	}
	return session, nil
}

// MergeMerchantGenerationIf implements domain.AIRuntimeSessionGenerationMerger.
func (r *postgresAIRuntimeControlRepository) MergeMerchantGenerationIf(
	ctx context.Context,
	tenantID,
	streamSessionID,
	scriptSetID,
	previousBatchID,
	batchID string,
) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE session_script_preparation
		SET state = state || jsonb_build_object(
			'merchant_generation',
			jsonb_build_object('script_set_id', $3::text, 'batch_id', $5::text,
				'product_ids', state #> '{merchant_generation_budget,product_ids}'))
		WHERE tenant_id = $1
		  AND session_id = $2
		  AND state #>> '{merchant_preparation,script_set_id}' = $3::text
		  AND (CASE WHEN state #>> '{merchant_generation,script_set_id}' = $3::text
		            THEN state #>> '{merchant_generation,batch_id}' END)
		      IS NOT DISTINCT FROM NULLIF($4::text, '')`,
		tenantID, streamSessionID, scriptSetID, previousBatchID, batchID)
	if err != nil {
		return false, fmt.Errorf("conditional merge merchant generation: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (r *postgresAIRuntimeControlRepository) ListActiveRuntimeSessions(ctx context.Context, limit int) ([]*domain.AIRuntimeSession, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.db.Query(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE status = 'active'
		ORDER BY updated_at ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list active AI runtime sessions: %w", err)
	}
	defer rows.Close()

	sessions := make([]*domain.AIRuntimeSession, 0)
	for rows.Next() {
		session, scanErr := scanAIRuntimeSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan active AI runtime session: %w", scanErr)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active AI runtime sessions: %w", err)
	}
	return sessions, nil
}

func (r *postgresAIRuntimeControlRepository) ListActiveRuntimeSessionsAfter(ctx context.Context, afterID string, limit int) ([]*domain.AIRuntimeSession, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.db.Query(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE status = 'active' AND ($1 = '' OR id > $1::uuid)
		ORDER BY id ASC
		LIMIT $2
	`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list active AI runtime sessions page: %w", err)
	}
	defer rows.Close()
	sessions := make([]*domain.AIRuntimeSession, 0)
	for rows.Next() {
		session, scanErr := scanAIRuntimeSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan active AI runtime session: %w", scanErr)
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (r *postgresAIRuntimeControlRepository) ResolveAISessionID(ctx context.Context, tenantID, streamSessionID string) (string, error) {
	var runtimeSessionID string
	err := r.db.QueryRow(ctx, `
		SELECT runtime_session_id
		FROM ai_runtime_sessions
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		  AND status = 'active'
		  AND runtime_session_id IS NOT NULL
	`, tenantID, streamSessionID).Scan(&runtimeSessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resolve AI runtime session id: %w", err)
	}
	return runtimeSessionID, nil
}

func (r *postgresAIRuntimeControlRepository) ValidateAIHostBinding(ctx context.Context, tenantID, aiHostID, aiHostConfigID string) error {
	var found bool
	if aiHostConfigID == "" {
		err := r.db.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM ai_hosts
				WHERE tenant_id = $1 AND id = $2
			)
		`, tenantID, aiHostID).Scan(&found)
		if err != nil {
			return fmt.Errorf("validate AI host binding: %w", err)
		}
	} else {
		err := r.db.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM ai_hosts h
				JOIN ai_host_configs c
				  ON c.ai_host_id = h.id
				 AND c.tenant_id = h.tenant_id
				WHERE h.tenant_id = $1
				  AND h.id = $2
				  AND c.id = $3
			)
		`, tenantID, aiHostID, aiHostConfigID).Scan(&found)
		if err != nil {
			return fmt.Errorf("validate AI host config binding: %w", err)
		}
	}
	if !found {
		return domain.ErrAIRuntimeAvatarNotFound
	}
	return nil
}

func (r *postgresAIRuntimeControlRepository) CreateRuntimeAvatar(ctx context.Context, avatar *domain.AIRuntimeAvatar) error {
	if avatar == nil {
		return fmt.Errorf("AI runtime avatar is required")
	}
	row := r.db.QueryRow(ctx, `
		INSERT INTO ai_runtime_avatars (
			tenant_id,
			ai_host_id,
			ai_host_config_id,
			runtime_avatar_id,
			scope,
			ref_photo_url,
			voice,
			status,
			created_by
		)
		VALUES (
			$1, $2, NULLIF($3, '')::uuid, $4, $5,
			NULLIF($6, ''), NULLIF($7, ''), $8, NULLIF($9, '')
		)
		RETURNING `+aiRuntimeAvatarColumns,
		avatar.TenantID,
		avatar.AIHostID,
		avatar.AIHostConfigID,
		avatar.RuntimeAvatarID,
		avatar.Scope,
		avatar.RefPhotoURL,
		avatar.Voice,
		avatar.Status,
		avatar.CreatedBy,
	)
	created, err := scanAIRuntimeAvatar(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.ErrAIRuntimeIdempotency
		}
		return fmt.Errorf("create AI runtime avatar: %w", err)
	}
	*avatar = *created
	return nil
}

func (r *postgresAIRuntimeControlRepository) GetRuntimeAvatar(ctx context.Context, tenantID, avatarID string) (*domain.AIRuntimeAvatar, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+aiRuntimeAvatarColumns+`
		FROM ai_runtime_avatars
		WHERE tenant_id = $1
		  AND id = $2
		  AND deleted_at IS NULL
	`, tenantID, avatarID)
	avatar, err := scanAIRuntimeAvatar(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeAvatarNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get AI runtime avatar: %w", err)
	}
	return avatar, nil
}

func (r *postgresAIRuntimeControlRepository) GetDefaultRuntimeAvatar(ctx context.Context, tenantID, aiHostID, aiHostConfigID string) (*domain.AIRuntimeAvatar, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+aiRuntimeAvatarColumns+`
		FROM ai_runtime_avatars
		WHERE tenant_id = $1
		  AND ai_host_id = $2
		  AND (ai_host_config_id = NULLIF($3, '')::uuid OR ai_host_config_id IS NULL)
		  AND status = 'ready'
		  AND deleted_at IS NULL
		ORDER BY (ai_host_config_id = NULLIF($3, '')::uuid) DESC, updated_at DESC
		LIMIT 1
	`, tenantID, aiHostID, aiHostConfigID)
	avatar, err := scanAIRuntimeAvatar(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeAvatarNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get default AI runtime avatar: %w", err)
	}
	return avatar, nil
}

func (r *postgresAIRuntimeControlRepository) ListRuntimeAvatars(ctx context.Context, tenantID, aiHostID string) ([]*domain.AIRuntimeAvatar, error) {
	query := `
		SELECT ` + aiRuntimeAvatarColumns + `
		FROM ai_runtime_avatars
		WHERE tenant_id = $1
		  AND deleted_at IS NULL`
	args := []any{tenantID}
	if aiHostID != "" {
		query += ` AND ai_host_id = $2`
		args = append(args, aiHostID)
	}
	query += ` ORDER BY updated_at DESC`

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list AI runtime avatars: %w", err)
	}
	defer rows.Close()

	avatars := make([]*domain.AIRuntimeAvatar, 0)
	for rows.Next() {
		avatar, scanErr := scanAIRuntimeAvatar(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan AI runtime avatar: %w", scanErr)
		}
		avatars = append(avatars, avatar)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate AI runtime avatars: %w", err)
	}
	return avatars, nil
}

func (r *postgresAIRuntimeControlRepository) UpdateRuntimeAvatar(ctx context.Context, avatar *domain.AIRuntimeAvatar) error {
	if avatar == nil {
		return fmt.Errorf("AI runtime avatar is required")
	}
	row := r.db.QueryRow(ctx, `
		UPDATE ai_runtime_avatars
		SET scope = $3,
		    ref_photo_url = NULLIF($4, ''),
		    voice = NULLIF($5, ''),
		    status = $6
		WHERE tenant_id = $1
		  AND id = $2
		  AND deleted_at IS NULL
		RETURNING `+aiRuntimeAvatarColumns,
		avatar.TenantID,
		avatar.ID,
		avatar.Scope,
		avatar.RefPhotoURL,
		avatar.Voice,
		avatar.Status,
	)
	updated, err := scanAIRuntimeAvatar(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrAIRuntimeAvatarNotFound
	}
	if err != nil {
		return fmt.Errorf("update AI runtime avatar: %w", err)
	}
	*avatar = *updated
	return nil
}

func (r *postgresAIRuntimeControlRepository) DeleteRuntimeAvatar(ctx context.Context, tenantID, avatarID string, deletedAt time.Time) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE ai_runtime_avatars
		SET status = 'deleted',
		    deleted_at = $3
		WHERE tenant_id = $1
		  AND id = $2
		  AND deleted_at IS NULL
	`, tenantID, avatarID, deletedAt)
	if err != nil {
		return fmt.Errorf("delete AI runtime avatar: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrAIRuntimeAvatarNotFound
	}
	return nil
}

func (r *postgresAIRuntimeControlRepository) getRuntimeSessionByStreamOrKey(
	ctx context.Context,
	tenantID string,
	streamSessionID string,
	idempotencyKey string,
) (*domain.AIRuntimeSession, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE tenant_id = $1
		  AND (stream_session_id = $2 OR idempotency_key = $3)
		ORDER BY CASE WHEN stream_session_id = $2 THEN 0 ELSE 1 END
		LIMIT 1
	`, tenantID, streamSessionID, idempotencyKey)
	session, err := scanAIRuntimeSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get claimed AI runtime session: %w", err)
	}
	return session, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

// MarkRuntimeSessionLost implements domain.RuntimeSessionSupervision (P0-FB-020).
func (r *postgresAIRuntimeControlRepository) MarkRuntimeSessionLost(ctx context.Context, tenantID, streamSessionID, generation, lastError string, at time.Time) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE ai_runtime_sessions
		SET status = 'failed', last_error = NULLIF($4, ''), stopped_at = $5
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		  AND status IN ('active', 'stopping')
		  AND metadata->>'execution_generation' = $3`,
		tenantID, streamSessionID, generation, lastError, at)
	if err != nil {
		return false, fmt.Errorf("mark AI runtime session lost: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ListStaleStartingRuntimeSessionsAfter implements domain.RuntimeSessionSupervision (P0-FB-020).
func (r *postgresAIRuntimeControlRepository) ListStaleStartingRuntimeSessionsAfter(ctx context.Context, olderThan time.Time, afterID string, limit int) ([]*domain.AIRuntimeSession, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.db.Query(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE status = 'starting' AND updated_at < $1 AND ($2 = '' OR id > $2::uuid)
		ORDER BY id ASC
		LIMIT $3
	`, olderThan, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list stale starting AI runtime sessions: %w", err)
	}
	defer rows.Close()
	sessions := make([]*domain.AIRuntimeSession, 0)
	for rows.Next() {
		session, scanErr := scanAIRuntimeSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan stale starting AI runtime session: %w", scanErr)
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// ListStaleStoppingRuntimeSessionsAfter implements domain.RuntimeSessionSupervision (P0-FB-020).
func (r *postgresAIRuntimeControlRepository) ListStaleStoppingRuntimeSessionsAfter(ctx context.Context, olderThan time.Time, afterID string, limit int) ([]*domain.AIRuntimeSession, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.db.Query(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE status = 'stopping' AND updated_at < $1 AND ($2 = '' OR id > $2::uuid)
		ORDER BY id ASC
		LIMIT $3
	`, olderThan, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list stale stopping AI runtime sessions: %w", err)
	}
	defer rows.Close()
	sessions := make([]*domain.AIRuntimeSession, 0)
	for rows.Next() {
		session, scanErr := scanAIRuntimeSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan stale stopping AI runtime session: %w", scanErr)
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// Includes retired P0 mappings: cleanup outlives supervisor fencing.
func (r *postgresAIRuntimeControlRepository) ListCleanupRuntimeSessionsAfter(ctx context.Context, afterID string, limit int) ([]*domain.AIRuntimeSession, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.db.Query(ctx, `
		SELECT `+aiRuntimeSessionColumns+`
		FROM ai_runtime_sessions
		WHERE status IN ('active', 'stopping', 'stopped', 'failed') AND metadata->>'execution_contract' = 'p0.execution.v1' AND ($1 = '' OR id > $1::uuid)
		ORDER BY id ASC
		LIMIT $2
	`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list active AI runtime sessions page: %w", err)
	}
	defer rows.Close()
	sessions := make([]*domain.AIRuntimeSession, 0)
	for rows.Next() {
		session, scanErr := scanAIRuntimeSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan active AI runtime session: %w", scanErr)
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}
