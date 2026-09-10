package repository

import (
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresLiveCommentBindingRepository) claimDueForPlatform(
	ctx context.Context,
	platform,
	workerID string,
	now,
	leaseUntil time.Time,
) (*domain.LiveCommentBinding, string, error) {
	claimToken := uuid.NewString()
	row := r.db.QueryRow(ctx, `
		WITH candidate AS (
			SELECT binding.id
			FROM platform_live_comment_bindings binding
			JOIN stream_sessions session
				ON session.tenant_id = binding.tenant_id AND session.id = binding.session_id
			WHERE binding.platform = $1
				AND binding.enabled = TRUE
				AND binding.state IN ($2, $3, $4)
				AND binding.next_poll_at <= $5
				AND (binding.lease_until IS NULL OR binding.lease_until <= $5)
				AND session.status IN ('preparing', 'ready', 'live', 'paused')
			ORDER BY binding.next_poll_at ASC, binding.created_at ASC
			FOR UPDATE OF binding SKIP LOCKED
			LIMIT 1
		)
		UPDATE platform_live_comment_bindings binding
		SET lease_owner = $6,
			lease_token = $7,
			lease_until = $8,
			updated_at = $5
		FROM candidate
		WHERE binding.id = candidate.id
		RETURNING binding.id, binding.tenant_id, binding.session_id,
			binding.platform_connection_id, binding.platform,
			binding.external_account_id, binding.connection_revision_at,
			COALESCE((SELECT external_session_id FROM stream_sessions WHERE id = binding.session_id AND tenant_id = binding.tenant_id), ''),
			COALESCE(binding.external_live_id, ''), COALESCE(binding.external_chat_id, ''),
			binding.state, COALESCE(binding.page_cursor, ''), binding.poll_interval_ms,
			binding.consecutive_failures, binding.bound_at`,
		strings.TrimSpace(platform),
		domain.LiveCommentBindingDiscovering,
		domain.LiveCommentBindingActive,
		domain.LiveCommentBindingBackoff,
		now.UTC(),
		strings.TrimSpace(workerID),
		claimToken,
		leaseUntil.UTC(),
	)

	var binding domain.LiveCommentBinding
	var pollIntervalMS int
	var boundAt sql.NullTime
	err := row.Scan(
		&binding.ID,
		&binding.TenantID,
		&binding.SessionID,
		&binding.PlatformConnectionID,
		&binding.Platform,
		&binding.ExternalAccountID,
		&binding.ConnectionRevisionAt,
		&binding.SessionExternalLiveID,
		&binding.ExternalLiveID,
		&binding.ExternalChatID,
		&binding.State,
		&binding.PageCursor,
		&pollIntervalMS,
		&binding.ConsecutiveFailures,
		&boundAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	binding.PollInterval = time.Duration(pollIntervalMS) * time.Millisecond
	if boundAt.Valid {
		value := boundAt.Time.UTC()
		binding.BoundAt = &value
	}
	return &binding, claimToken, nil
}

func (r *postgresLiveCommentBindingRepository) ClaimTwitchRegistrationDue(
	ctx context.Context,
	workerID string,
	now,
	leaseUntil time.Time,
) (*domain.LiveCommentBinding, string, error) {
	claimToken := uuid.NewString()
	row := r.db.QueryRow(ctx, `
		WITH candidate AS (
			SELECT id
			FROM platform_live_comment_bindings
			WHERE platform = $1
				AND enabled = TRUE
				AND state IN ($2, $3)
				AND next_poll_at <= $4
				AND (lease_until IS NULL OR lease_until <= $4)
			ORDER BY next_poll_at ASC, created_at ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE platform_live_comment_bindings binding
		SET lease_owner = $5,
			lease_token = $6,
			lease_until = $7,
			updated_at = $4
		FROM candidate
		WHERE binding.id = candidate.id
		RETURNING binding.id, binding.tenant_id, binding.session_id,
			binding.platform_connection_id, binding.platform,
			binding.external_account_id, binding.connection_revision_at,
			COALESCE((SELECT external_session_id FROM stream_sessions WHERE id = binding.session_id AND tenant_id = binding.tenant_id), ''),
			COALESCE(binding.external_live_id, ''), COALESCE(binding.external_chat_id, ''),
			COALESCE(binding.provider_subscription_id, ''),
			COALESCE(binding.provider_subscription_type, ''),
			COALESCE(binding.provider_subscription_status, ''),
			binding.provider_subscription_registered_at,
			binding.provider_subscription_verified_at,
			binding.state, COALESCE(binding.page_cursor, ''), binding.poll_interval_ms,
			binding.consecutive_failures, binding.bound_at`,
		domain.PlatformTwitch,
		domain.LiveCommentBindingDiscovering,
		domain.LiveCommentBindingBackoff,
		now.UTC(),
		strings.TrimSpace(workerID),
		claimToken,
		leaseUntil.UTC(),
	)
	binding, err := scanProviderLiveCommentBinding(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return binding, claimToken, nil
}

func (r *postgresLiveCommentBindingRepository) BindDiscoveredChat(
	ctx context.Context,
	bindingID,
	claimToken,
	externalLiveID,
	externalChatID string,
	boundAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET external_live_id = $3,
			external_chat_id = $4,
			state = $5,
			page_cursor = NULL,
			bound_at = $6,
			next_poll_at = $6,
			consecutive_failures = 0,
			last_error_code = NULL,
			updated_at = $6
		WHERE id = $1 AND lease_token = $2 AND lease_until > $6`,
		bindingID,
		claimToken,
		strings.TrimSpace(externalLiveID),
		strings.TrimSpace(externalChatID),
		domain.LiveCommentBindingActive,
		boundAt.UTC(),
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}

func (r *postgresLiveCommentBindingRepository) RegisterProviderSubscription(
	ctx context.Context,
	bindingID,
	claimToken,
	subscriptionID,
	subscriptionType,
	status string,
	registeredAt,
	nextCheckAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET provider_subscription_id = $3,
			provider_subscription_type = $4,
			provider_subscription_status = $5,
			provider_subscription_registered_at = $6,
			provider_subscription_verified_at = NULL,
			state = $7,
			next_poll_at = $8,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			consecutive_failures = 0,
			last_error_code = NULL,
			updated_at = $6
		WHERE id = $1 AND lease_token = $2 AND lease_until > $6`,
		bindingID,
		claimToken,
		strings.TrimSpace(subscriptionID),
		strings.TrimSpace(subscriptionType),
		strings.TrimSpace(status),
		registeredAt.UTC(),
		domain.LiveCommentBindingDiscovering,
		nextCheckAt.UTC(),
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}

func (r *postgresLiveCommentBindingRepository) ConfirmProviderSubscription(
	ctx context.Context,
	platform,
	subscriptionID,
	subscriptionType,
	externalAccountID string,
	verifiedAt time.Time,
) (*domain.LiveCommentBinding, error) {
	row := r.db.QueryRow(ctx, `
		UPDATE platform_live_comment_bindings
		SET provider_subscription_status = 'verification_confirmed',
			provider_subscription_verified_at = $5,
			state = $6,
			enabled = TRUE,
			bound_at = COALESCE(bound_at, $5),
			next_poll_at = $5,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			consecutive_failures = 0,
			last_error_code = NULL,
			updated_at = $5
		WHERE platform = $1
			AND provider_subscription_id = $2
			AND provider_subscription_type = $3
			AND external_account_id = $4
		RETURNING id, tenant_id, session_id, platform_connection_id, platform,
			external_account_id, connection_revision_at, '',
			COALESCE(external_live_id, ''), COALESCE(external_chat_id, ''),
			COALESCE(provider_subscription_id, ''), COALESCE(provider_subscription_type, ''),
			COALESCE(provider_subscription_status, ''), provider_subscription_registered_at,
			provider_subscription_verified_at, state, COALESCE(page_cursor, ''),
			poll_interval_ms, consecutive_failures, bound_at`,
		strings.TrimSpace(platform),
		strings.TrimSpace(subscriptionID),
		strings.TrimSpace(subscriptionType),
		strings.TrimSpace(externalAccountID),
		verifiedAt.UTC(),
		domain.LiveCommentBindingActive,
	)
	binding, err := scanProviderLiveCommentBinding(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProviderSubscriptionNotFound
	}
	return binding, err
}

func (r *postgresLiveCommentBindingRepository) ResolveProviderCommentBinding(
	ctx context.Context,
	platform,
	subscriptionID,
	subscriptionType,
	externalAccountID string,
	receivedAt time.Time,
) (*domain.LiveCommentBinding, error) {
	row := r.db.QueryRow(ctx, `
		UPDATE platform_live_comment_bindings
		SET provider_subscription_status = 'enabled',
			last_success_at = $5,
			updated_at = $5
		WHERE platform = $1
			AND provider_subscription_id = $2
			AND provider_subscription_type = $3
			AND external_account_id = $4
			AND enabled = TRUE
			AND state = $6
			AND provider_subscription_verified_at IS NOT NULL
		RETURNING id, tenant_id, session_id, platform_connection_id, platform,
			external_account_id, connection_revision_at, '',
			COALESCE(external_live_id, ''), COALESCE(external_chat_id, ''),
			COALESCE(provider_subscription_id, ''), COALESCE(provider_subscription_type, ''),
			COALESCE(provider_subscription_status, ''), provider_subscription_registered_at,
			provider_subscription_verified_at, state, COALESCE(page_cursor, ''),
			poll_interval_ms, consecutive_failures, bound_at`,
		strings.TrimSpace(platform),
		strings.TrimSpace(subscriptionID),
		strings.TrimSpace(subscriptionType),
		strings.TrimSpace(externalAccountID),
		receivedAt.UTC(),
		domain.LiveCommentBindingActive,
	)
	binding, err := scanProviderLiveCommentBinding(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProviderSubscriptionNotFound
	}
	return binding, err
}
