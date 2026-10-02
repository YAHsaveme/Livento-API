package repository

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"time"
)

type postgresLiveCommentBindingRepository struct {
	db *pgxpool.Pool
}

func NewPostgresLiveCommentBindingRepository(db *pgxpool.Pool) domain.LiveCommentBindingRepository {
	return &postgresLiveCommentBindingRepository{db: db}
}

func (r *postgresLiveCommentBindingRepository) EnsureEligibleYouTubeBindings(ctx context.Context, now time.Time, limit int) (int64, error) {
	limit = boundedBindingLimit(limit)
	tag, err := r.db.Exec(ctx, `
		WITH eligible AS (
			SELECT s.tenant_id, s.id AS session_id, s.platform_connection_id,
				c.external_account_id, c.updated_at AS connection_revision_at
			FROM stream_sessions s
			JOIN platform_connections c
				ON c.tenant_id = s.tenant_id
				AND c.id = s.platform_connection_id
				AND c.platform = s.platform
				AND c.external_account_id = s.platform_account_id
			WHERE s.platform = $1
				AND s.status IN ('preparing', 'ready', 'live', 'paused')
				AND c.status = $2
			ORDER BY s.priority DESC, s.scheduled_start_at ASC
			LIMIT $3
		)
		INSERT INTO platform_live_comment_bindings (
			id, tenant_id, session_id, platform_connection_id, platform,
			external_account_id, connection_revision_at, state, enabled,
			next_poll_at, created_at, updated_at
		)
		SELECT gen_random_uuid(), tenant_id, session_id, platform_connection_id, $1,
			external_account_id, connection_revision_at, $4, TRUE, $5, $5, $5
		FROM eligible
		ON CONFLICT (tenant_id, session_id, platform) DO UPDATE SET
			connection_revision_at = EXCLUDED.connection_revision_at,
			platform_connection_id = EXCLUDED.platform_connection_id,
			external_account_id = EXCLUDED.external_account_id,
			state = CASE
				WHEN platform_live_comment_bindings.state = $6
					AND EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN $4
				ELSE platform_live_comment_bindings.state
			END,
			enabled = CASE
				WHEN platform_live_comment_bindings.state = $6
					AND EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN TRUE
				ELSE platform_live_comment_bindings.enabled
			END,
			next_poll_at = CASE
				WHEN platform_live_comment_bindings.state = $6
					AND EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN EXCLUDED.next_poll_at
				ELSE platform_live_comment_bindings.next_poll_at
			END`,
		domain.PlatformYouTube,
		domain.ConnectionStatusActive,
		limit,
		domain.LiveCommentBindingDiscovering,
		now.UTC(),
		domain.LiveCommentBindingAuthRequired,
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (r *postgresLiveCommentBindingRepository) EnsureEligibleFacebookBindings(ctx context.Context, now, boundAt time.Time, limit int) (int64, error) {
	limit = boundedBindingLimit(limit)
	tag, err := r.db.Exec(ctx, `
		WITH eligible AS (
			SELECT s.tenant_id, s.id AS session_id, s.platform_connection_id,
				c.external_account_id, c.updated_at AS connection_revision_at,
				btrim(s.external_session_id) AS external_live_id
			FROM stream_sessions s
			JOIN platform_connections c
				ON c.tenant_id = s.tenant_id
				AND c.id = s.platform_connection_id
				AND c.platform = s.platform
				AND c.external_account_id = s.platform_account_id
			WHERE s.platform = $1
				AND s.status IN ('preparing', 'ready', 'live', 'paused')
				AND c.status = $2
				AND NULLIF(btrim(s.external_session_id), '') IS NOT NULL
			ORDER BY s.priority DESC, s.scheduled_start_at ASC
			LIMIT $3
		)
		INSERT INTO platform_live_comment_bindings (
			id, tenant_id, session_id, platform_connection_id, platform,
			external_account_id, connection_revision_at, external_live_id,
			external_chat_id, state, enabled, bound_at, next_poll_at,
			created_at, updated_at
		)
		SELECT gen_random_uuid(), tenant_id, session_id, platform_connection_id, $1,
			external_account_id, connection_revision_at, external_live_id,
			external_live_id, $4, TRUE, $5, $6, $6, $6
		FROM eligible
		ON CONFLICT (tenant_id, session_id, platform) DO UPDATE SET
			platform_connection_id = EXCLUDED.platform_connection_id,
			external_account_id = EXCLUDED.external_account_id,
			connection_revision_at = EXCLUDED.connection_revision_at,
			external_live_id = EXCLUDED.external_live_id,
			external_chat_id = EXCLUDED.external_chat_id,
			state = CASE
				WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
					OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN $4 ELSE platform_live_comment_bindings.state END,
			enabled = CASE
				WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
					OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN TRUE ELSE platform_live_comment_bindings.enabled END,
			page_cursor = CASE
				WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
				THEN NULL ELSE platform_live_comment_bindings.page_cursor END,
			bound_at = CASE
				WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
				THEN $5 ELSE platform_live_comment_bindings.bound_at END,
			next_poll_at = CASE
				WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
					OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN $6 ELSE platform_live_comment_bindings.next_poll_at END,
		ended_at = CASE
			WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
				OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
			THEN NULL ELSE platform_live_comment_bindings.ended_at END,
		lease_owner = CASE
			WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
				OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
			THEN NULL ELSE platform_live_comment_bindings.lease_owner END,
		lease_token = CASE
			WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
				OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
			THEN NULL ELSE platform_live_comment_bindings.lease_token END,
		lease_until = CASE
			WHEN EXCLUDED.external_live_id IS DISTINCT FROM platform_live_comment_bindings.external_live_id
				OR EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
			THEN NULL ELSE platform_live_comment_bindings.lease_until END,
		updated_at = $6`,
		domain.PlatformFacebook,
		domain.ConnectionStatusActive,
		limit,
		domain.LiveCommentBindingActive,
		boundAt.UTC(),
		now.UTC(),
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (r *postgresLiveCommentBindingRepository) EnsureEligibleTwitchBindings(ctx context.Context, now time.Time, limit int) (int64, error) {
	limit = boundedBindingLimit(limit)
	tag, err := r.db.Exec(ctx, `
		WITH ranked AS (
			SELECT s.tenant_id, s.id AS session_id, s.platform_connection_id,
				c.external_account_id, c.updated_at AS connection_revision_at,
				ROW_NUMBER() OVER (
					PARTITION BY s.tenant_id, s.platform_connection_id
					ORDER BY
						CASE s.status
							WHEN 'live' THEN 0
							WHEN 'ready' THEN 1
							WHEN 'paused' THEN 2
							ELSE 3
						END,
						s.priority DESC,
						s.scheduled_start_at ASC,
						s.id ASC
				) AS connection_rank
			FROM stream_sessions s
			JOIN platform_connections c
				ON c.tenant_id = s.tenant_id
				AND c.id = s.platform_connection_id
				AND c.platform = s.platform
				AND c.external_account_id = s.platform_account_id
			WHERE s.platform = $1
				AND s.status IN ('preparing', 'ready', 'live', 'paused')
				AND c.status = $2
		), eligible AS (
			SELECT tenant_id, session_id, platform_connection_id,
				external_account_id, connection_revision_at
			FROM ranked
			WHERE connection_rank = 1
			ORDER BY tenant_id, platform_connection_id
			LIMIT $3
		), rebound AS (
			UPDATE platform_live_comment_bindings binding
			SET session_id = eligible.session_id,
				external_account_id = eligible.external_account_id,
				connection_revision_at = eligible.connection_revision_at,
				ended_at = NULL,
				updated_at = $5
			FROM eligible
			WHERE binding.tenant_id = eligible.tenant_id
				AND binding.platform_connection_id = eligible.platform_connection_id
				AND binding.platform = $1
				AND binding.enabled = TRUE
				AND binding.session_id <> eligible.session_id
			RETURNING binding.id
		)
		INSERT INTO platform_live_comment_bindings (
			id, tenant_id, session_id, platform_connection_id, platform,
			external_account_id, connection_revision_at, state, enabled,
			next_poll_at, created_at, updated_at
		)
		SELECT gen_random_uuid(), tenant_id, session_id, platform_connection_id, $1,
			external_account_id, connection_revision_at, $4, TRUE, $5, $5, $5
		FROM eligible
		WHERE NOT EXISTS (
			SELECT 1
			FROM platform_live_comment_bindings existing
			WHERE existing.tenant_id = eligible.tenant_id
				AND existing.platform_connection_id = eligible.platform_connection_id
				AND existing.platform = $1
				AND existing.enabled = TRUE
		)
		ON CONFLICT (tenant_id, session_id, platform) DO UPDATE SET
			connection_revision_at = EXCLUDED.connection_revision_at,
			platform_connection_id = EXCLUDED.platform_connection_id,
			external_account_id = EXCLUDED.external_account_id,
			state = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN $4 ELSE platform_live_comment_bindings.state END,
			enabled = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN TRUE ELSE platform_live_comment_bindings.enabled END,
			next_poll_at = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN EXCLUDED.next_poll_at ELSE platform_live_comment_bindings.next_poll_at END,
			provider_subscription_id = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN NULL ELSE platform_live_comment_bindings.provider_subscription_id END,
			provider_subscription_type = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN NULL ELSE platform_live_comment_bindings.provider_subscription_type END,
			provider_subscription_status = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN NULL ELSE platform_live_comment_bindings.provider_subscription_status END,
			provider_subscription_registered_at = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN NULL ELSE platform_live_comment_bindings.provider_subscription_registered_at END,
			provider_subscription_verified_at = CASE
				WHEN EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at
				THEN NULL ELSE platform_live_comment_bindings.provider_subscription_verified_at END`,
		domain.PlatformTwitch,
		domain.ConnectionStatusActive,
		limit,
		domain.LiveCommentBindingDiscovering,
		now.UTC(),
	)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (r *postgresLiveCommentBindingRepository) ClaimDue(
	ctx context.Context,
	workerID string,
	now,
	leaseUntil time.Time,
) (*domain.LiveCommentBinding, string, error) {
	return r.claimDueForPlatform(ctx, domain.PlatformYouTube, workerID, now, leaseUntil)
}

func (r *postgresLiveCommentBindingRepository) ClaimFacebookDue(
	ctx context.Context,
	workerID string,
	now,
	leaseUntil time.Time,
) (*domain.LiveCommentBinding, string, error) {
	return r.claimDueForPlatform(ctx, domain.PlatformFacebook, workerID, now, leaseUntil)
}
