package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresStreamRepo) ClaimSessionsForEnding(ctx context.Context, now time.Time, limit int) ([]*domain.StreamSession, error) {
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
		WHERE status = ANY($1)
			AND scheduled_end_at IS NOT NULL
			AND scheduled_end_at <= $2
		ORDER BY scheduled_end_at ASC, priority DESC
		LIMIT $3
		FOR UPDATE SKIP LOCKED`,
		sessionColumns,
	)

	rows, err := tx.Query(ctx, query, []domain.StreamStatus{domain.StatusLive, domain.StatusPaused}, now.UTC(), limit)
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
		transitioned, err := transitionLocked(ctx, tx, session, domain.StatusEnding, domain.StatusPatch{
			Reason:     "scheduled_end_reached",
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

func (r *postgresStreamRepo) ListSessionEvents(ctx context.Context, tenantID, sessionID string, limit int) ([]*domain.StatusEvent, error) {
	if limit <= 0 {
		limit = 50
	}

	query := `
		SELECT id, session_id, tenant_id, from_status, to_status, reason, actor_id, metadata, occurred_at
		FROM stream_session_status_events
		WHERE tenant_id = $1 AND session_id = $2
		ORDER BY occurred_at ASC, id ASC
		LIMIT $3`

	rows, err := r.db.Query(ctx, query, tenantID, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []*domain.StatusEvent
	for rows.Next() {
		event, err := scanStatusEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (r *postgresStreamRepo) ReplaceSessionCast(
	ctx context.Context,
	tenantID string,
	sessionID string,
	actorID string,
	members []domain.StreamCastMember,
	occurredAt time.Time,
) ([]domain.StreamCastMember, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	lockedSession, err := getSessionForUpdate(ctx, tx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if lockedSession.Status != domain.StatusDraft && lockedSession.Status != domain.StatusScheduled {
		return nil, fmt.Errorf("%w: cast can only change while session is draft or scheduled", domain.ErrInvalidStatusTransition)
	}
	previous, err := listSessionCastTx(ctx, tx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM stream_session_cast_members WHERE tenant_id = $1 AND stream_session_id = $2`, tenantID, sessionID); err != nil {
		return nil, err
	}
	if err := insertSessionCast(ctx, tx, members); err != nil {
		return nil, err
	}

	var primary *domain.StreamCastMember
	hostIDs := make([]string, 0, len(members))
	for index := range members {
		hostIDs = append(hostIDs, members[index].AIHostID)
		if members[index].Role == domain.StreamCastRolePrimary {
			primary = &members[index]
		}
	}
	if primary == nil {
		return nil, fmt.Errorf("%w: primary cast member is required", domain.ErrValidation)
	}
	hostIDsJSON, err := json.Marshal(hostIDs)
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE stream_sessions
		SET ai_host_id = $1,
			ai_host_config_id = $2,
			metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{ai_host_ids}', $3::jsonb, true),
			updated_by = $4,
			updated_at = $5
		WHERE tenant_id = $6 AND id = $7`,
		primary.AIHostID,
		primary.AIHostConfigID,
		hostIDsJSON,
		nullableString(actorID),
		occurredAt.UTC(),
		tenantID,
		sessionID,
	)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrSessionNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return previous, nil
}

func (r *postgresStreamRepo) ListSessionCast(ctx context.Context, tenantID, sessionID string) ([]domain.StreamCastMember, error) {
	return listSessionCastQuery(ctx, r.db, tenantID, sessionID)
}

type castRowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func listSessionCastTx(ctx context.Context, tx pgx.Tx, tenantID, sessionID string) ([]domain.StreamCastMember, error) {
	return listSessionCastQuery(ctx, tx, tenantID, sessionID)
}

func listSessionCastQuery(ctx context.Context, querier castRowsQuerier, tenantID, sessionID string) ([]domain.StreamCastMember, error) {
	rows, err := querier.Query(ctx, `
		SELECT id, tenant_id, stream_session_id, ai_host_id, ai_host_config_id, role, position, created_by, created_at, updated_at, avatar_catalog_id::text, voice_id
		FROM stream_session_cast_members
		WHERE tenant_id = $1 AND stream_session_id = $2
		ORDER BY position ASC, created_at ASC`, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	members := make([]domain.StreamCastMember, 0)
	for rows.Next() {
		member, err := scanStreamCastMember(rows)
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, rows.Err()
}

func (r *postgresStreamRepo) hydrateSessionCasts(ctx context.Context, tenantID string, sessions []*domain.StreamSession) error {
	if len(sessions) == 0 {
		return nil
	}
	args := make([]any, 0, len(sessions)+1)
	args = append(args, tenantID)
	placeholders := make([]string, 0, len(sessions))
	byID := make(map[string]*domain.StreamSession, len(sessions))
	for _, session := range sessions {
		args = append(args, session.ID)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
		byID[session.ID] = session
	}
	query := fmt.Sprintf(`
		SELECT id, tenant_id, stream_session_id, ai_host_id, ai_host_config_id, role, position, created_by, created_at, updated_at, avatar_catalog_id::text, voice_id
		FROM stream_session_cast_members
		WHERE tenant_id = $1 AND stream_session_id IN (%s)
		ORDER BY stream_session_id, position ASC`, strings.Join(placeholders, ","))
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		member, err := scanStreamCastMember(rows)
		if err != nil {
			return err
		}
		if session := byID[member.StreamSessionID]; session != nil {
			session.Cast = append(session.Cast, member)
		}
	}
	return rows.Err()
}

func insertSessionCast(ctx context.Context, tx pgx.Tx, members []domain.StreamCastMember) error {
	for _, member := range members {
		// A chosen catalog avatar must be active, visible to the tenant (platform row or its own) and within its plan:
		// the same rule as the picker and ai-host-service.
		tag, err := tx.Exec(ctx, `
			INSERT INTO stream_session_cast_members (
				id, tenant_id, stream_session_id, ai_host_id, ai_host_config_id,
				role, position, created_by, created_at, updated_at, avatar_catalog_id, voice_id
			)
			SELECT $1, $2, $3, host.id, config.id, $6, $7, $8, $9, $10, $11::uuid, $12
			FROM ai_hosts AS host
			JOIN ai_host_configs AS config
				ON config.id = $5
				AND config.ai_host_id = host.id
				AND config.tenant_id = host.tenant_id
			WHERE host.id = $4
				AND host.tenant_id = $2
				AND config.status = 'active'
				AND ($11::uuid IS NULL OR EXISTS (
					SELECT 1
					FROM avatar_catalog catalog
					WHERE catalog.id = $11::uuid
					  AND catalog.status = 'active'
					  AND (catalog.owner_tenant_id IS NULL OR catalog.owner_tenant_id = $2)
					  AND (catalog.min_plan_code IS NULL OR EXISTS (
						SELECT 1
						FROM customer_subscriptions subscription
						JOIN service_plans owned ON owned.id = subscription.plan_id
						JOIN service_plans minimum ON minimum.code = catalog.min_plan_code
						WHERE subscription.tenant_id = $2
						  AND subscription.status = 'active'
						  AND (subscription.current_period_end IS NULL OR subscription.current_period_end > CURRENT_TIMESTAMP)
						  AND COALESCE(owned.eligibility_rank, owned.sort_order) >= COALESCE(minimum.eligibility_rank, minimum.sort_order)
					  ))
				))`,
			member.ID,
			member.TenantID,
			member.StreamSessionID,
			member.AIHostID,
			member.AIHostConfigID,
			member.Role,
			member.Position,
			nullableString(member.CreatedBy),
			member.CreatedAt.UTC(),
			member.UpdatedAt.UTC(),
			nullableString(member.AvatarCatalogID),
			nullableString(member.VoiceID),
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: cast host/config must be active and belong to the tenant, and a chosen avatar must be available to this workspace", domain.ErrValidation)
		}
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanStreamCastMember(row scanner) (domain.StreamCastMember, error) {
	var member domain.StreamCastMember
	var role string
	var createdBy, avatarCatalogID, voiceID sql.NullString
	err := row.Scan(
		&member.ID,
		&member.TenantID,
		&member.StreamSessionID,
		&member.AIHostID,
		&member.AIHostConfigID,
		&role,
		&member.Position,
		&createdBy,
		&member.CreatedAt,
		&member.UpdatedAt,
		&avatarCatalogID,
		&voiceID,
	)
	member.Role = domain.StreamCastRole(role)
	member.CreatedBy = createdBy.String
	member.AvatarCatalogID = avatarCatalogID.String
	member.VoiceID = voiceID.String
	return member, err
}
