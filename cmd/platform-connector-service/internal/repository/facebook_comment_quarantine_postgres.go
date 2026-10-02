package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// QuarantineFacebookComment records malformed Graph evidence without creating a
// canonical inbox item. The binding fence is checked and locked in the same
// transaction as the insert, so a stale worker cannot write evidence for a
// rebound Live either.
func (r *postgresLiveCommentBindingRepository) QuarantineFacebookComment(
	ctx context.Context,
	fence domain.FacebookCommentIntakeFence,
	comment domain.FacebookCommentQuarantine,
	observedAt time.Time,
) error {
	comment, err := normalizeFacebookCommentQuarantine(comment)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := ensureFacebookCommentFence(ctx, tx, fence); err != nil {
		return err
	}

	contentHash := facebookCommentQuarantineHash(comment)
	var storedHash string
	err = tx.QueryRow(ctx, `
		INSERT INTO facebook_comment_quarantine (
			tenant_id, session_id, binding_id, platform_connection_id,
			external_account_id, external_live_id, source_comment_id,
			author_id, author_name, message, provider_created_time,
			reason, content_hash, observed_at, created_at
		)
		VALUES (
			$1, $2, $3, $4,
			$5, $6, $7,
			$8, $9, $10, $11,
			$12, $13, $14, $14
		)
		ON CONFLICT (tenant_id, binding_id, source_comment_id) DO NOTHING
		RETURNING content_hash`,
		strings.TrimSpace(fence.TenantID),
		strings.TrimSpace(fence.SessionID),
		strings.TrimSpace(fence.BindingID),
		strings.TrimSpace(fence.PlatformConnectionID),
		strings.TrimSpace(fence.ExternalAccountID),
		strings.TrimSpace(fence.ExternalLiveID),
		comment.SourceCommentID,
		nullableString(comment.AuthorID),
		nullableString(comment.AuthorName),
		comment.Message,
		comment.CreatedTimeRaw,
		comment.Reason,
		contentHash,
		observedAt.UTC(),
	).Scan(&storedHash)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			SELECT content_hash
			FROM facebook_comment_quarantine
			WHERE tenant_id = $1 AND binding_id = $2 AND source_comment_id = $3
			FOR KEY SHARE`,
			strings.TrimSpace(fence.TenantID),
			strings.TrimSpace(fence.BindingID),
			comment.SourceCommentID,
		).Scan(&storedHash)
	}
	if err != nil {
		return err
	}
	if storedHash != contentHash {
		return domain.ErrFacebookCommentQuarantineConflict
	}
	return tx.Commit(ctx)
}

func normalizeFacebookCommentQuarantine(comment domain.FacebookCommentQuarantine) (domain.FacebookCommentQuarantine, error) {
	comment.SourceCommentID = strings.TrimSpace(comment.SourceCommentID)
	comment.AuthorID = strings.TrimSpace(comment.AuthorID)
	comment.AuthorName = strings.TrimSpace(comment.AuthorName)
	comment.Message = strings.TrimSpace(comment.Message)
	comment.Reason = strings.TrimSpace(comment.Reason)
	if comment.SourceCommentID == "" || comment.Message == "" {
		return domain.FacebookCommentQuarantine{}, fmt.Errorf("facebook quarantine source comment ID and message are required")
	}
	switch comment.Reason {
	case domain.FacebookCommentQuarantineMissingCreatedTime, domain.FacebookCommentQuarantineInvalidCreatedTime:
	case domain.FacebookCommentQuarantineOverLimit, domain.FacebookCommentQuarantineIdentityConflict:
		if utf8.RuneCountInString(comment.Message) > domain.FacebookCommentQuarantineMessageMaxRunes {
			return domain.FacebookCommentQuarantine{}, fmt.Errorf("facebook quarantine message exceeds the bounded prefix length")
		}
	default:
		return domain.FacebookCommentQuarantine{}, fmt.Errorf("facebook quarantine reason is invalid")
	}
	if comment.Reason == domain.FacebookCommentQuarantineMissingCreatedTime && strings.TrimSpace(comment.CreatedTimeRaw) != "" {
		return domain.FacebookCommentQuarantine{}, fmt.Errorf("facebook missing created_time quarantine has a provider value")
	}
	if comment.Reason == domain.FacebookCommentQuarantineInvalidCreatedTime && strings.TrimSpace(comment.CreatedTimeRaw) == "" {
		return domain.FacebookCommentQuarantine{}, fmt.Errorf("facebook invalid created_time quarantine is missing the provider value")
	}
	return comment, nil
}

func facebookCommentQuarantineHash(comment domain.FacebookCommentQuarantine) string {
	return sha256Hex(
		comment.SourceCommentID,
		comment.AuthorID,
		comment.AuthorName,
		comment.Message,
		comment.CreatedTimeRaw,
		comment.Reason,
	)
}
