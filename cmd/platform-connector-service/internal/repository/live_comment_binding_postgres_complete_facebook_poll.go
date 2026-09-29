package repository

import (
	"context"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// CompleteFacebookPoll takes key-share locks on the current session and Page
// binding before moving the cursor. A Live/connection rebind therefore fences
// a poll result even when it races after Graph has returned but before cursor
// completion. A due backoff claim is accepted so a successful retry restores
// the binding to active.
func (r *postgresLiveCommentBindingRepository) CompleteFacebookPoll(
	ctx context.Context,
	bindingID,
	claimToken,
	pageCursor string,
	pollInterval time.Duration,
	completedAt time.Time,
) error {
	pollInterval = boundedPollInterval(pollInterval)
	tag, err := r.db.Exec(ctx, `
		WITH authoritative AS (
			SELECT binding.id
			FROM platform_live_comment_bindings binding
			JOIN stream_sessions session
				ON session.tenant_id = binding.tenant_id AND session.id = binding.session_id
			JOIN platform_connections connection
				ON connection.tenant_id = binding.tenant_id AND connection.id = binding.platform_connection_id
			WHERE binding.id = $1
				AND binding.lease_token = $2
				AND binding.lease_until > $7
				AND binding.platform = $8
				AND binding.enabled = TRUE
				AND binding.state IN ($9, $11)
				AND session.platform = $8
				AND session.platform_connection_id = binding.platform_connection_id
				AND session.platform_account_id = binding.external_account_id
				AND btrim(COALESCE(session.external_session_id, '')) = binding.external_live_id
				AND session.status IN ('preparing', 'ready', 'live', 'paused')
				AND connection.platform = $8
				AND connection.external_account_id = binding.external_account_id
				AND connection.status = $10
			FOR KEY SHARE OF binding, session, connection
		)
		UPDATE platform_live_comment_bindings binding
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
		FROM authoritative
		WHERE binding.id = authoritative.id
			AND binding.lease_token = $2`,
		strings.TrimSpace(bindingID),
		strings.TrimSpace(claimToken),
		domain.LiveCommentBindingActive,
		strings.TrimSpace(pageCursor),
		int(pollInterval/time.Millisecond),
		completedAt.UTC().Add(pollInterval),
		completedAt.UTC(),
		domain.PlatformFacebook,
		domain.LiveCommentBindingActive,
		domain.ConnectionStatusActive,
		domain.LiveCommentBindingBackoff,
	)
	return bindingClaimResult(tag.RowsAffected(), err)
}
