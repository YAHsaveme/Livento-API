package repository

import (
	"context"
	"database/sql"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresLiveCommentBindingRepository) MarkProviderSubscriptionRevoked(
	ctx context.Context,
	platform,
	subscriptionID,
	subscriptionType,
	status string,
	revokedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET provider_subscription_status = $4,
			state = $5,
			enabled = FALSE,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			last_error_code = 'provider_subscription_revoked',
			ended_at = $6,
			updated_at = $6
		WHERE platform = $1
			AND provider_subscription_id = $2
			AND provider_subscription_type = $3`,
		strings.TrimSpace(platform),
		strings.TrimSpace(subscriptionID),
		strings.TrimSpace(subscriptionType),
		safeProviderSubscriptionStatus(status),
		domain.LiveCommentBindingEnded,
		revokedAt.UTC(),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrProviderSubscriptionNotFound
	}
	return nil
}

func (r *postgresLiveCommentBindingRepository) CompletePoll(
	ctx context.Context,
	bindingID,
	claimToken,
	pageCursor string,
	pollInterval time.Duration,
	completedAt time.Time,
) error {
	pollInterval = boundedPollInterval(pollInterval)
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET state = $3,
			page_cursor = NULLIF($4, ''),
			poll_interval_ms = $5,
			next_poll_at = $6,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			consecutive_failures = 0,
			last_error_code = NULL,
			last_success_at = $7,
			updated_at = $7
		WHERE id = $1 AND lease_token = $2 AND lease_until > $7`,
		bindingID,
		claimToken,
		domain.LiveCommentBindingActive,
		strings.TrimSpace(pageCursor),
		int(pollInterval/time.Millisecond),
		completedAt.UTC().Add(pollInterval),
		completedAt.UTC(),
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}

func (r *postgresLiveCommentBindingRepository) MarkBackoff(
	ctx context.Context,
	bindingID,
	claimToken,
	errorCode string,
	nextPollAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET state = $3,
			next_poll_at = $4,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			consecutive_failures = consecutive_failures + 1,
			last_error_code = $5,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND lease_token = $2 AND lease_until > CURRENT_TIMESTAMP`,
		bindingID,
		claimToken,
		domain.LiveCommentBindingBackoff,
		nextPollAt.UTC(),
		safeBindingErrorCode(errorCode),
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}

func (r *postgresLiveCommentBindingRepository) MarkAuthRequired(
	ctx context.Context,
	bindingID,
	claimToken,
	errorCode string,
	at time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET state = $3,
			enabled = FALSE,
			next_poll_at = $4,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			consecutive_failures = consecutive_failures + 1,
			last_error_code = $5,
			updated_at = $4
		WHERE id = $1 AND lease_token = $2 AND lease_until > $4`,
		bindingID,
		claimToken,
		domain.LiveCommentBindingAuthRequired,
		at.UTC(),
		safeBindingErrorCode(errorCode),
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}

func (r *postgresLiveCommentBindingRepository) MarkEnded(
	ctx context.Context,
	bindingID,
	claimToken,
	reason string,
	endedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET state = $3,
			enabled = FALSE,
			lease_owner = NULL,
			lease_token = NULL,
			lease_until = NULL,
			last_error_code = $4,
			ended_at = $5,
			updated_at = $5
		WHERE id = $1 AND lease_token = $2 AND lease_until > $5`,
		bindingID,
		claimToken,
		domain.LiveCommentBindingEnded,
		safeBindingErrorCode(reason),
		endedAt.UTC(),
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}

func bindingClaimResult(rows int64, err error) error {
	if err != nil {
		return err
	}
	if rows == 0 {
		return domain.ErrLiveCommentBindingClaimLost
	}
	return nil
}

func boundedBindingLimit(value int) int {
	if value < 1 {
		return 100
	}
	if value > 1000 {
		return 1000
	}
	return value
}

func boundedPollInterval(value time.Duration) time.Duration {
	if value < time.Second {
		return time.Second
	}
	if value > 10*time.Minute {
		return 10 * time.Minute
	}
	return value
}

func safeBindingErrorCode(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "collector_error"
	}
	if len(value) > 128 {
		return value[:128]
	}
	return value
}

func safeProviderSubscriptionStatus(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "revoked"
	}
	if len(value) > 64 {
		return value[:64]
	}
	return value
}

func scanProviderLiveCommentBinding(row scannable) (*domain.LiveCommentBinding, error) {
	var binding domain.LiveCommentBinding
	var pollIntervalMS int
	var registeredAt, verifiedAt, boundAt sql.NullTime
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
		&binding.ProviderSubscriptionID,
		&binding.ProviderSubscriptionType,
		&binding.ProviderSubscriptionStatus,
		&registeredAt,
		&verifiedAt,
		&binding.State,
		&binding.PageCursor,
		&pollIntervalMS,
		&binding.ConsecutiveFailures,
		&boundAt,
	)
	if err != nil {
		return nil, err
	}
	binding.PollInterval = time.Duration(pollIntervalMS) * time.Millisecond
	if registeredAt.Valid {
		value := registeredAt.Time.UTC()
		binding.ProviderSubscriptionRegisteredAt = &value
	}
	if verifiedAt.Valid {
		value := verifiedAt.Time.UTC()
		binding.ProviderSubscriptionVerifiedAt = &value
	}
	if boundAt.Valid {
		value := boundAt.Time.UTC()
		binding.BoundAt = &value
	}
	return &binding, nil
}
