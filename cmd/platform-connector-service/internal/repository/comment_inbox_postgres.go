package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const commentInboxColumns = `
	id, canonical_dedupe_key, content_hash, raw_event_id, publish_status,
	publish_attempts, published_at, canonical_payload`

const commentClaimPublishBatchSQL = `
	WITH candidates AS (
		SELECT tenant_id, id
		FROM platform_comment_inbox
		WHERE published_at IS NULL
			AND publish_attempts < $2
			AND (
				publish_status = $6
				OR (publish_status = $7 AND updated_at <= $3)
				OR (
					publish_status = $5
					AND publish_lease_until <= CURRENT_TIMESTAMP
				)
			)
		ORDER BY created_at ASC, id ASC
		LIMIT $1
		FOR UPDATE SKIP LOCKED
	)
	UPDATE platform_comment_inbox AS inbox
	SET publish_status = $5,
		publish_claim_token = gen_random_uuid(),
		publish_lease_until = $4,
		publish_attempts = inbox.publish_attempts + 1,
		last_publish_error = NULL,
		updated_at = CURRENT_TIMESTAMP
	FROM candidates
	WHERE inbox.tenant_id = candidates.tenant_id
		AND inbox.id = candidates.id
	RETURNING inbox.tenant_id, inbox.publish_claim_token,
		inbox.id, inbox.canonical_dedupe_key, inbox.content_hash,
		inbox.raw_event_id, inbox.publish_status, inbox.publish_attempts,
		inbox.published_at, inbox.canonical_payload`

var commentPlatformIdentifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,49}$`)

type postgresCommentInboxRepository struct {
	db *pgxpool.Pool
}

func NewPostgresCommentInboxRepository(db *pgxpool.Pool) domain.DurableCommentInboxRepository {
	return &postgresCommentInboxRepository{db: db}
}

func (r *postgresCommentInboxRepository) StoreCanonical(
	ctx context.Context,
	message domain.NormalizedChatMessage,
) (*domain.CommentInboxRecord, bool, error) {
	return r.storeCanonical(ctx, message, nil)
}

func (r *postgresCommentInboxRepository) StoreFacebookCanonical(
	ctx context.Context,
	message domain.NormalizedChatMessage,
	fence domain.FacebookCommentIntakeFence,
) (*domain.CommentInboxRecord, bool, error) {
	return r.storeCanonical(ctx, message, &fence)
}

func (r *postgresCommentInboxRepository) storeCanonical(
	ctx context.Context,
	message domain.NormalizedChatMessage,
	facebookFence *domain.FacebookCommentIntakeFence,
) (*domain.CommentInboxRecord, bool, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	if facebookFence != nil {
		if !facebookFenceMatchesMessage(*facebookFence, message) {
			return nil, false, domain.ErrCommentBindingMismatch
		}
		if err := ensureFacebookCommentFence(ctx, tx, *facebookFence); err != nil {
			return nil, false, err
		}
	}
	message, err = bindCommentToSession(ctx, tx, message)
	if err != nil {
		return nil, false, err
	}

	dedupeKey := canonicalCommentDedupeKey(message)
	contentHash := canonicalCommentContentHash(message)
	rawEventID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("livestream.chat.message.received\x00"+dedupeKey)).String()
	inboxID := uuid.NewString()
	message.Metadata = cloneCommentMetadata(message.Metadata)
	message.Metadata["comment_inbox_id"] = inboxID
	message.Metadata["comment_dedupe_key"] = dedupeKey
	message.Metadata["platform_account_id"] = message.PlatformAccountID
	if message.PlatformConnectionID != "" {
		message.Metadata["platform_connection_id"] = message.PlatformConnectionID
	}
	canonicalPayload, err := json.Marshal(message)
	if err != nil {
		return nil, false, fmt.Errorf("marshal canonical comment: %w", err)
	}

	query := fmt.Sprintf(`
		INSERT INTO platform_comment_inbox (
			id, tenant_id, session_id, platform, platform_connection_id,
			external_account_id, external_message_id, canonical_dedupe_key,
			content_hash, upstream_event_id, request_id, correlation_id,
			idempotency_key, source, author_id, author_username, message,
			normalized_text, language, metadata, canonical_payload, occurred_at,
			raw_event_id, publish_status, created_at, updated_at
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8,
			$9, $10, $11, $12,
			$13, $14, $15, $16, $17,
			$18, $19, $20, $21, $22,
			$23, '%s', $24, $24
		)
		ON CONFLICT DO NOTHING
		RETURNING %s`, domain.CommentPublishPending, commentInboxColumns)

	var metadataJSON []byte
	metadataJSON, err = json.Marshal(message.Metadata)
	if err != nil {
		return nil, false, fmt.Errorf("marshal comment metadata: %w", err)
	}
	now := time.Now().UTC()
	record, insertErr := scanCommentInbox(tx.QueryRow(ctx, query,
		inboxID,
		message.TenantID,
		message.SessionID,
		message.Platform,
		nullableString(message.PlatformConnectionID),
		message.PlatformAccountID,
		message.PlatformMessageID,
		dedupeKey,
		contentHash,
		nullableString(message.EventID),
		nullableString(message.RequestID),
		nullableString(message.CorrelationID),
		message.IdempotencyKey,
		message.Source,
		nullableString(message.UserID),
		nullableString(message.UserName),
		message.Message,
		message.NormalizedText,
		nullableString(message.Language),
		metadataJSON,
		canonicalPayload,
		message.ReceivedAt,
		rawEventID,
		now,
	))
	created := insertErr == nil
	if insertErr != nil && !errors.Is(insertErr, pgx.ErrNoRows) {
		return nil, false, insertErr
	}
	if !created {
		record, err = loadExistingComment(ctx, tx, message, dedupeKey)
		if err != nil {
			return nil, false, err
		}
		if record.ContentHash != contentHash {
			return nil, false, domain.ErrCommentIdempotencyConflict
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return record, created, nil
}

func (r *postgresCommentInboxRepository) ClaimForPublish(
	ctx context.Context,
	tenantID,
	inboxID string,
	leaseUntil time.Time,
) (string, bool, error) {
	claimToken := uuid.NewString()
	var returnedToken string
	err := r.db.QueryRow(ctx, `
		UPDATE platform_comment_inbox
		SET publish_status = $3,
			publish_claim_token = $4,
			publish_lease_until = $5,
			publish_attempts = publish_attempts + 1,
			last_publish_error = NULL,
			updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $1
			AND id = $2
			AND published_at IS NULL
			AND (
				publish_status IN ($6, $7)
				OR (publish_status = $3 AND publish_lease_until <= CURRENT_TIMESTAMP)
			)
		RETURNING publish_claim_token`,
		tenantID,
		inboxID,
		domain.CommentPublishPublishing,
		claimToken,
		leaseUntil.UTC(),
		domain.CommentPublishPending,
		domain.CommentPublishFailed,
	).Scan(&returnedToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return returnedToken, true, nil
}

func (r *postgresCommentInboxRepository) ClaimPublishBatch(
	ctx context.Context,
	batchSize,
	maxAttempts int,
	retryBefore,
	leaseUntil time.Time,
) ([]domain.CommentPublishClaim, error) {
	if batchSize <= 0 || maxAttempts <= 0 {
		return nil, errors.New("comment publish batch size and max attempts must be positive")
	}

	rows, err := r.db.Query(
		ctx,
		commentClaimPublishBatchSQL,
		batchSize,
		maxAttempts,
		retryBefore.UTC(),
		leaseUntil.UTC(),
		domain.CommentPublishPublishing,
		domain.CommentPublishPending,
		domain.CommentPublishFailed,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	claims := make([]domain.CommentPublishClaim, 0, batchSize)
	for rows.Next() {
		claim, err := scanCommentPublishClaim(rows)
		if err != nil {
			return nil, err
		}
		claims = append(claims, *claim)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return claims, nil
}

func (r *postgresCommentInboxRepository) MarkPublished(
	ctx context.Context,
	tenantID,
	inboxID,
	claimToken,
	rawEventID string,
	publishedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_comment_inbox
		SET publish_status = $4,
			raw_event_id = $5,
			published_at = $6,
			publish_claim_token = NULL,
			publish_lease_until = NULL,
			last_publish_error = NULL,
			updated_at = $6
		WHERE tenant_id = $1 AND id = $2
			AND publish_status = $7
			AND publish_claim_token = $3`,
		tenantID,
		inboxID,
		claimToken,
		domain.CommentPublishPublished,
		rawEventID,
		publishedAt.UTC(),
		domain.CommentPublishPublishing,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrCommentPublishClaimLost
	}
	return nil
}

func (r *postgresCommentInboxRepository) MarkPublishFailed(
	ctx context.Context,
	tenantID,
	inboxID,
	claimToken,
	reason string,
	failedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_comment_inbox
		SET publish_status = $4,
			publish_claim_token = NULL,
			publish_lease_until = NULL,
			last_publish_error = $5,
			updated_at = $6
		WHERE tenant_id = $1 AND id = $2
			AND publish_status = $7
			AND publish_claim_token = $3`,
		tenantID,
		inboxID,
		domain.CommentPublishPublishing,
		domain.CommentPublishFailed,
		truncateCommentError(reason),
		failedAt.UTC(),
		domain.CommentPublishPublishing,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrCommentPublishClaimLost
	}
	return nil
}

func commentMetadataString(metadata map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := metadata[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func bindCommentToSession(ctx context.Context, tx pgx.Tx, message domain.NormalizedChatMessage) (domain.NormalizedChatMessage, error) {
	var sessionPlatform, sessionAccountID string
	var sessionConnectionID sql.NullString
	var sessionExternalID sql.NullString
	err := tx.QueryRow(ctx, `
		SELECT platform, platform_account_id, platform_connection_id, external_session_id
		FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2
		FOR KEY SHARE`, message.TenantID, message.SessionID).Scan(
		&sessionPlatform,
		&sessionAccountID,
		&sessionConnectionID,
		&sessionExternalID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.NormalizedChatMessage{}, domain.ErrCommentSessionNotFound
	}
	if err != nil {
		return domain.NormalizedChatMessage{}, err
	}

	requestedPlatform := strings.ToLower(strings.TrimSpace(message.Platform))
	message.Source = strings.ToLower(strings.TrimSpace(firstCommentValue(message.Source, requestedPlatform)))
	if !commentPlatformIdentifier.MatchString(message.Source) {
		return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
	}
	sessionPlatform = strings.ToLower(strings.TrimSpace(sessionPlatform))
	if requestedPlatform != "" && requestedPlatform != domain.PlatformAPI && requestedPlatform != domain.PlatformSimulator && requestedPlatform != sessionPlatform {
		return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
	}
	message.Platform = sessionPlatform

	requestedAccountID := strings.TrimSpace(message.PlatformAccountID)
	if requestedAccountID != "" && requestedAccountID != sessionAccountID {
		return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
	}
	if sessionAccountID == "" {
		return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
	}
	message.PlatformAccountID = sessionAccountID
	if message.Metadata == nil {
		message.Metadata = map[string]any{}
	}
	requestedExternalID := strings.TrimSpace(commentMetadataString(message.Metadata, "external_session_id", "facebook_live_video_id"))
	if requestedExternalID != "" && requestedExternalID != strings.TrimSpace(sessionExternalID.String) {
		return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
	}
	if requestedExternalID != "" {
		message.Metadata["external_session_id"] = requestedExternalID
	}

	requestedConnectionID := strings.TrimSpace(message.PlatformConnectionID)
	if sessionConnectionID.Valid && requestedConnectionID != "" && requestedConnectionID != sessionConnectionID.String {
		return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
	}
	message.PlatformConnectionID = firstCommentValue(requestedConnectionID, sessionConnectionID.String)
	if message.PlatformConnectionID != "" {
		var connectionPlatform, externalAccountID, status string
		err := tx.QueryRow(ctx, `
			SELECT platform, external_account_id, status
			FROM platform_connections
			WHERE tenant_id = $1 AND id = $2
			FOR KEY SHARE`, message.TenantID, message.PlatformConnectionID).Scan(
			&connectionPlatform,
			&externalAccountID,
			&status,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
		}
		if err != nil {
			return domain.NormalizedChatMessage{}, err
		}
		if !strings.EqualFold(connectionPlatform, message.Platform) || externalAccountID != message.PlatformAccountID || status != domain.ConnectionStatusActive {
			return domain.NormalizedChatMessage{}, domain.ErrCommentBindingMismatch
		}
	}
	return message, nil
}

func loadExistingComment(
	ctx context.Context,
	tx pgx.Tx,
	message domain.NormalizedChatMessage,
	dedupeKey string,
) (*domain.CommentInboxRecord, error) {
	query := fmt.Sprintf(`
		SELECT %s
		FROM platform_comment_inbox
		WHERE tenant_id = $1
			AND (
				canonical_dedupe_key = $2
				OR (
					session_id = $3 AND platform = $4
					AND external_account_id = $5 AND external_message_id = $6
				)
			)
		ORDER BY created_at ASC
		LIMIT 1`, commentInboxColumns)
	record, err := scanCommentInbox(tx.QueryRow(ctx, query,
		message.TenantID,
		dedupeKey,
		message.SessionID,
		message.Platform,
		message.PlatformAccountID,
		message.PlatformMessageID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrCommentInboxNotFound
	}
	return record, err
}

func scanCommentInbox(row scannable) (*domain.CommentInboxRecord, error) {
	var record domain.CommentInboxRecord
	var publishedAt sql.NullTime
	var canonicalPayload []byte
	err := row.Scan(
		&record.ID,
		&record.DedupeKey,
		&record.ContentHash,
		&record.RawEventID,
		&record.PublishStatus,
		&record.PublishAttempts,
		&publishedAt,
		&canonicalPayload,
	)
	if err != nil {
		return nil, err
	}
	if publishedAt.Valid {
		value := publishedAt.Time.UTC()
		record.PublishedAt = &value
	}
	if err := json.Unmarshal(canonicalPayload, &record.CanonicalMessage); err != nil {
		return nil, fmt.Errorf("decode canonical comment inbox payload: %w", err)
	}
	return &record, nil
}

func scanCommentPublishClaim(row scannable) (*domain.CommentPublishClaim, error) {
	var claim domain.CommentPublishClaim
	var publishedAt sql.NullTime
	var canonicalPayload []byte
	err := row.Scan(
		&claim.TenantID,
		&claim.ClaimToken,
		&claim.Record.ID,
		&claim.Record.DedupeKey,
		&claim.Record.ContentHash,
		&claim.Record.RawEventID,
		&claim.Record.PublishStatus,
		&claim.Record.PublishAttempts,
		&publishedAt,
		&canonicalPayload,
	)
	if err != nil {
		return nil, err
	}
	if publishedAt.Valid {
		value := publishedAt.Time.UTC()
		claim.Record.PublishedAt = &value
	}
	if err := json.Unmarshal(canonicalPayload, &claim.Record.CanonicalMessage); err != nil {
		return nil, fmt.Errorf("decode canonical comment publish claim: %w", err)
	}
	return &claim, nil
}

func canonicalCommentDedupeKey(message domain.NormalizedChatMessage) string {
	return sha256Hex(
		message.TenantID,
		message.SessionID,
		message.Platform,
		message.PlatformAccountID,
		message.PlatformMessageID,
	)
}

func canonicalCommentContentHash(message domain.NormalizedChatMessage) string {
	values := []string{
		message.TenantID,
		message.SessionID,
		message.Platform,
		message.PlatformAccountID,
		message.PlatformMessageID,
		message.UserID,
		message.UserName,
		message.NormalizedText,
		message.Language,
	}
	// Only Facebook supplies a provider timestamp. Other platforms fall back to
	// the processing clock, which differs on every redelivery, so their hash
	// stays exactly as it was before the timestamp was added.
	if strings.EqualFold(message.Platform, domain.PlatformFacebook) {
		values = append(values, message.ReceivedAt.UTC().Format(time.RFC3339Nano))
	}
	return sha256Hex(values...)
}

func facebookFenceMatchesMessage(fence domain.FacebookCommentIntakeFence, message domain.NormalizedChatMessage) bool {
	return strings.TrimSpace(message.TenantID) == strings.TrimSpace(fence.TenantID) &&
		strings.TrimSpace(message.SessionID) == strings.TrimSpace(fence.SessionID) &&
		strings.EqualFold(strings.TrimSpace(message.Platform), domain.PlatformFacebook) &&
		strings.TrimSpace(message.PlatformConnectionID) == strings.TrimSpace(fence.PlatformConnectionID) &&
		strings.TrimSpace(message.PlatformAccountID) == strings.TrimSpace(fence.ExternalAccountID) &&
		commentMetadataString(message.Metadata, "external_session_id", "facebook_live_video_id") == strings.TrimSpace(fence.ExternalLiveID)
}

func ensureFacebookCommentFence(ctx context.Context, tx pgx.Tx, fence domain.FacebookCommentIntakeFence) error {
	if strings.TrimSpace(fence.BindingID) == "" || strings.TrimSpace(fence.ClaimToken) == "" ||
		strings.TrimSpace(fence.TenantID) == "" || strings.TrimSpace(fence.SessionID) == "" ||
		strings.TrimSpace(fence.PlatformConnectionID) == "" || strings.TrimSpace(fence.ExternalAccountID) == "" ||
		strings.TrimSpace(fence.ExternalLiveID) == "" {
		return domain.ErrLiveCommentBindingClaimLost
	}
	var matched bool
	err := tx.QueryRow(ctx, `
		SELECT TRUE
		FROM platform_live_comment_bindings binding
		JOIN stream_sessions session
			ON session.tenant_id = binding.tenant_id AND session.id = binding.session_id
		JOIN platform_connections connection
			ON connection.tenant_id = binding.tenant_id AND connection.id = binding.platform_connection_id
		WHERE binding.id = $1
			AND binding.lease_token = $2
			AND binding.lease_until > CURRENT_TIMESTAMP
			AND binding.tenant_id = $3
			AND binding.session_id = $4
			AND binding.platform_connection_id = $5
			AND binding.external_account_id = $6
			AND binding.external_live_id = $7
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
		FOR KEY SHARE OF binding, session, connection`,
		strings.TrimSpace(fence.BindingID),
		strings.TrimSpace(fence.ClaimToken),
		strings.TrimSpace(fence.TenantID),
		strings.TrimSpace(fence.SessionID),
		strings.TrimSpace(fence.PlatformConnectionID),
		strings.TrimSpace(fence.ExternalAccountID),
		strings.TrimSpace(fence.ExternalLiveID),
		domain.PlatformFacebook,
		domain.LiveCommentBindingActive,
		domain.ConnectionStatusActive,
		domain.LiveCommentBindingBackoff,
	).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrLiveCommentBindingClaimLost
	}
	return err
}

func sha256Hex(values ...string) string {
	hash := sha256.New()
	for _, value := range values {
		_, _ = hash.Write([]byte(strings.TrimSpace(value)))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func cloneCommentMetadata(metadata map[string]any) map[string]any {
	cloned := make(map[string]any, len(metadata)+4)
	for key, value := range metadata {
		cloned[key] = value
	}
	return cloned
}

func firstCommentValue(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func truncateCommentError(value string) string {
	value = strings.TrimSpace(value)
	const limit = 1000
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
