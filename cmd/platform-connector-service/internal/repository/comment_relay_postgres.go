package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const commentRelayGrantColumns = `
	id, tenant_id, session_id, label, created_by, expires_at,
	last_seen_at, last_message_at, message_count, revoked_at, revoked_by,
	created_at, updated_at`

type postgresCommentRelayGrantRepository struct {
	db *pgxpool.Pool
}

func NewPostgresCommentRelayGrantRepository(db *pgxpool.Pool) domain.CommentRelayGrantRepository {
	return &postgresCommentRelayGrantRepository{db: db}
}

func (r *postgresCommentRelayGrantRepository) CreateCommentRelayGrant(
	ctx context.Context,
	grant domain.CommentRelayGrant,
	tokenHash string,
	maxActive int,
) (*domain.CommentRelayGrant, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var status string
	err = tx.QueryRow(ctx, `
		SELECT status
		FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2
		FOR UPDATE`, grant.TenantID, grant.SessionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrCommentRelaySessionInactive
	}
	if err != nil {
		return nil, err
	}
	if !commentRelaySessionStatusAllowed(status) {
		return nil, domain.ErrCommentRelaySessionInactive
	}

	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*)
		FROM platform_comment_relay_grants
		WHERE tenant_id = $1 AND session_id = $2
			AND revoked_at IS NULL AND expires_at > $3`,
		grant.TenantID, grant.SessionID, grant.CreatedAt.UTC(),
	).Scan(&activeCount); err != nil {
		return nil, err
	}
	if activeCount >= maxActive {
		return nil, domain.ErrCommentRelayGrantLimit
	}

	query := `
		INSERT INTO platform_comment_relay_grants (
			id, tenant_id, session_id, token_hash, label, created_by,
			expires_at, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		RETURNING ` + commentRelayGrantColumns
	created, err := scanCommentRelayGrant(tx.QueryRow(ctx, query,
		grant.ID,
		grant.TenantID,
		grant.SessionID,
		tokenHash,
		grant.Label,
		grant.CreatedBy,
		grant.ExpiresAt.UTC(),
		grant.CreatedAt.UTC(),
	))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return created, nil
}

func (r *postgresCommentRelayGrantRepository) ListCommentRelayGrants(
	ctx context.Context,
	tenantID,
	sessionID string,
) ([]domain.CommentRelayGrant, error) {
	rows, err := r.db.Query(ctx, `
		SELECT `+commentRelayGrantColumns+`
		FROM platform_comment_relay_grants
		WHERE tenant_id = $1 AND session_id = $2
		ORDER BY created_at DESC`, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]domain.CommentRelayGrant, 0)
	for rows.Next() {
		item, err := scanCommentRelayGrant(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	return items, rows.Err()
}

func (r *postgresCommentRelayGrantRepository) RevokeCommentRelayGrant(
	ctx context.Context,
	tenantID,
	sessionID,
	grantID,
	actorID string,
	revokedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_comment_relay_grants
		SET revoked_at = $5, revoked_by = $4, updated_at = $5
		WHERE tenant_id = $1 AND session_id = $2 AND id = $3
			AND revoked_at IS NULL`, tenantID, sessionID, grantID, actorID, revokedAt.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrCommentRelayGrantNotFound
	}
	return nil
}

func (r *postgresCommentRelayGrantRepository) ResolveCommentRelayGrant(
	ctx context.Context,
	tokenHash string,
	usedAt time.Time,
) (*domain.ResolvedCommentRelayGrant, error) {
	var resolved domain.ResolvedCommentRelayGrant
	err := r.db.QueryRow(ctx, `
		UPDATE platform_comment_relay_grants AS grant
		SET last_seen_at = $2,
			last_message_at = $2,
			message_count = grant.message_count + 1,
			updated_at = $2
		FROM stream_sessions AS session
		WHERE grant.token_hash = $1
			AND grant.revoked_at IS NULL
			AND grant.expires_at > $2
			AND session.tenant_id = grant.tenant_id
			AND session.id = grant.session_id
			AND session.status IN ('scheduled', 'preparing', 'ready', 'live', 'paused')
		RETURNING grant.id, grant.tenant_id, grant.session_id`, tokenHash, usedAt.UTC()).Scan(
		&resolved.GrantID,
		&resolved.TenantID,
		&resolved.SessionID,
	)
	if err == nil {
		return &resolved, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	var expiresAt time.Time
	var revokedAt sql.NullTime
	err = r.db.QueryRow(ctx, `
		SELECT expires_at, revoked_at
		FROM platform_comment_relay_grants
		WHERE token_hash = $1`, tokenHash).Scan(&expiresAt, &revokedAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, domain.ErrCommentRelayGrantNotFound
	case err != nil:
		return nil, err
	case revokedAt.Valid:
		return nil, domain.ErrCommentRelayGrantRevoked
	case !expiresAt.After(usedAt):
		return nil, domain.ErrCommentRelayGrantExpired
	default:
		return nil, domain.ErrCommentRelaySessionInactive
	}
}

func scanCommentRelayGrant(row scannable) (*domain.CommentRelayGrant, error) {
	var item domain.CommentRelayGrant
	var lastSeenAt, lastMessageAt, revokedAt sql.NullTime
	var revokedBy sql.NullString
	err := row.Scan(
		&item.ID,
		&item.TenantID,
		&item.SessionID,
		&item.Label,
		&item.CreatedBy,
		&item.ExpiresAt,
		&lastSeenAt,
		&lastMessageAt,
		&item.MessageCount,
		&revokedAt,
		&revokedBy,
		&item.CreatedAt,
		&item.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	item.LastSeenAt = nullableTimePtr(lastSeenAt)
	item.LastMessageAt = nullableTimePtr(lastMessageAt)
	item.RevokedAt = nullableTimePtr(revokedAt)
	if revokedBy.Valid {
		item.RevokedBy = revokedBy.String
	}
	return &item, nil
}

func nullableTimePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	result := value.Time.UTC()
	return &result
}

func commentRelaySessionStatusAllowed(status string) bool {
	switch status {
	case "scheduled", "preparing", "ready", "live", "paused":
		return true
	default:
		return false
	}
}
