package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type postgresSessionCommentReadinessRepository struct {
	db *pgxpool.Pool
}

func NewPostgresSessionCommentReadinessRepository(db *pgxpool.Pool) domain.SessionCommentReadinessRepository {
	return &postgresSessionCommentReadinessRepository{db: db}
}

func (r *postgresSessionCommentReadinessRepository) GetSessionCommentReadiness(
	ctx context.Context,
	tenantID,
	sessionID string,
	now time.Time,
) (*domain.SessionCommentReadiness, error) {
	row := r.db.QueryRow(ctx, `
		WITH active_subscription AS (
			SELECT cs.entitlements_snapshot AS entitlements
			FROM customer_subscriptions cs
			WHERE cs.tenant_id = $1
				AND cs.status = 'active'
				AND (cs.current_period_start IS NULL OR cs.current_period_start <= $3)
				AND (cs.current_period_end IS NULL OR cs.current_period_end > $3)
			LIMIT 1
		), effective_entitlements AS (
			SELECT entitlements FROM active_subscription
			UNION ALL
			SELECT sp.entitlements
			FROM service_plans sp
			WHERE sp.code = 'free'
				AND sp.is_active = TRUE
				AND NOT EXISTS (SELECT 1 FROM active_subscription)
			LIMIT 1
		), inbox AS (
			SELECT
				MAX(occurred_at) AS last_comment_at,
				COUNT(*) FILTER (WHERE publish_status IN ('pending', 'publishing', 'failed')) AS pending_delivery_count
			FROM platform_comment_inbox
			WHERE tenant_id = $1 AND session_id = $2
		), relays AS (
			SELECT COUNT(*) AS active_companion_count
			FROM platform_comment_relay_grants
			WHERE tenant_id = $1
				AND session_id = $2
				AND revoked_at IS NULL
				AND expires_at > $3
		)
		SELECT
			s.tenant_id,
			s.id,
			s.platform,
			COALESCE(pc.status = 'active', FALSE) AS account_connected,
			COALESCE(
				b.id IS NOT NULL AND b.state NOT IN ('ended', 'disabled', 'failed'),
				FALSE
			) AS session_linked,
			COALESCE(b.state, ''),
			b.last_success_at,
			inbox.last_comment_at,
			COALESCE(inbox.pending_delivery_count, 0),
			COALESCE(relays.active_companion_count, 0),
			COALESCE((SELECT (entitlements ->> 'realtime_comments')::boolean FROM effective_entitlements), FALSE)
		FROM stream_sessions s
		LEFT JOIN platform_connections pc
			ON pc.tenant_id = s.tenant_id AND pc.id = s.platform_connection_id
		LEFT JOIN platform_live_comment_bindings b
			ON b.tenant_id = s.tenant_id AND b.session_id = s.id AND b.platform = s.platform
		CROSS JOIN inbox
		CROSS JOIN relays
		WHERE s.tenant_id = $1 AND s.id = $2
		LIMIT 1`, tenantID, sessionID, now.UTC())

	result := &domain.SessionCommentReadiness{UpdatedAt: now.UTC()}
	var bindingState string
	if err := row.Scan(
		&result.TenantID,
		&result.SessionID,
		&result.Platform,
		&result.AccountConnected,
		&result.SessionLinked,
		&bindingState,
		&result.LastSourceSuccessAt,
		&result.LastCommentAt,
		&result.PendingDeliveryCount,
		&result.ActiveCompanionCount,
		&result.RealtimeCommentsEntitled,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrSessionCommentReadinessNotFound
		}
		return nil, err
	}

	result.ProviderBindingState = bindingState
	result.SourceMode, result.State = deriveCommentSourceState(
		result.SessionLinked,
		bindingState,
		result.ActiveCompanionCount,
	)
	return result, nil
}

func deriveCommentSourceState(sessionLinked bool, bindingState string, activeCompanions int) (string, string) {
	if sessionLinked {
		switch bindingState {
		case domain.LiveCommentBindingActive:
			return domain.CommentSourceProviderAPI, domain.CommentReadinessReady
		case domain.LiveCommentBindingDiscovering:
			return domain.CommentSourceProviderAPI, domain.CommentReadinessProvisioning
		case domain.LiveCommentBindingBackoff:
			return domain.CommentSourceProviderAPI, domain.CommentReadinessDegraded
		case domain.LiveCommentBindingAuthRequired:
			return domain.CommentSourceProviderAPI, domain.CommentReadinessActionRequired
		default:
			return domain.CommentSourceProviderAPI, domain.CommentReadinessUnavailable
		}
	}
	if activeCompanions > 0 {
		return domain.CommentSourceCompanion, domain.CommentReadinessReady
	}
	return domain.CommentSourceUnavailable, domain.CommentReadinessUnavailable
}
