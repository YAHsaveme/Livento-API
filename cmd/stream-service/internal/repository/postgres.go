package repository

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
)

const sessionColumns = `
	id,
	tenant_id,
	ai_host_id,
	ai_host_config_id,
	title,
	description,
	platform,
	platform_account_id,
	platform_connection_id,
	external_session_id,
	status,
	auto_start,
	priority,
	scheduled_start_at,
	scheduled_end_at,
	actual_start_at,
	actual_end_at,
	failure_reason,
	cancellation_reason,
	metadata,
	created_by,
	updated_by,
	created_at,
	updated_at,
	create_idempotency_key,
	create_request_hash`

type postgresStreamRepo struct {
	db *pgxpool.Pool
}

// WithEgressStartLock prevents two tabs or service replicas from starting the
// same kind of output for a room between the active-egress check and LiveKit's
// start response. The callback is intentionally bounded by the request context.
func (r *postgresStreamRepo) WithEgressStartLock(ctx context.Context, tenantID, sessionID string, operation func() (*domain.LiveKitEgressInfo, error)) (*domain.LiveKitEgressInfo, error) {
	// Same dedicated-connection lock as WithGoLiveLock: the operation re-enters the pool, so the
	// lock must not hold a pool connection (round-3 HIGH). The former FOR UPDATE on the session
	// row is replaced by a plain existence check: the advisory lock serializes every egress start
	// and every terminal-transition egress stop (WithEgressLock, same key), and a row lock held on
	// this side connection would block the operation's own session updates. The window this opens
	// (End/Cancel finishing during the LiveKit call) is closed by the post-start session re-check
	// in startEgressLocked plus the egress stop that terminal transitions run under this lock.
	var result *domain.LiveKitEgressInfo
	err := r.withDedicatedAdvisoryLock(ctx, egressStartLockSlots, egressLockKey(tenantID, sessionID), func(conn *pgx.Conn) error {
		var exists int
		if err := conn.QueryRow(ctx, `SELECT 1 FROM stream_sessions WHERE tenant_id = $1 AND id = $2`, tenantID, sessionID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrSessionNotFound
			}
			return err
		}
		var opErr error
		result, opErr = operation()
		return opErr
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// WithEgressLock runs fn under the per-session egress lock without the existence check, for
// terminal transitions that must stop the session's egress.
func (r *postgresStreamRepo) WithEgressLock(ctx context.Context, tenantID, sessionID string, fn func() error) error {
	return r.withDedicatedAdvisoryLock(ctx, egressStartLockSlots, egressLockKey(tenantID, sessionID), func(*pgx.Conn) error { return fn() })
}

func egressLockKey(tenantID, sessionID string) string {
	return strings.TrimSpace(tenantID) + ":" + strings.TrimSpace(sessionID) + ":livekit-egress-start"
}

func NewPostgresStreamRepository(db *pgxpool.Pool) domain.StreamRepository {
	return &postgresStreamRepo{db: db}
}

func (r *postgresStreamRepo) CreateSession(ctx context.Context, session *domain.StreamSession) error {
	metadataJSON, err := marshalMetadata(session.Metadata)
	if err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if session.CreateIdempotencyKey != "" {
		lockKey := session.TenantID + ":stream-create:" + session.CreateIdempotencyKey
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
			return err
		}
		existingQuery := fmt.Sprintf("SELECT %s FROM stream_sessions WHERE tenant_id = $1 AND create_idempotency_key = $2", sessionColumns)
		existing, err := scanSession(tx.QueryRow(ctx, existingQuery, session.TenantID, session.CreateIdempotencyKey))
		if err == nil {
			if existing.CreateRequestHash != session.CreateRequestHash {
				return domain.ErrIdempotencyConflict
			}
			cast, err := listSessionCastTx(ctx, tx, session.TenantID, existing.ID)
			if err != nil {
				return err
			}
			existing.Cast = cast
			*session = *existing
			return domain.ErrIdempotencyReplay
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if err := validateFacebookSessionBinding(ctx, tx, session); err != nil {
		return err
	}

	query := `
		INSERT INTO stream_sessions (
			id, tenant_id, ai_host_id, ai_host_config_id, title, description,
			platform, platform_account_id, platform_connection_id, status, auto_start, priority,
			scheduled_start_at, scheduled_end_at, metadata, created_by,
			updated_by, created_at, updated_at, create_idempotency_key,
			create_request_hash
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11, $12,
			$13, $14, $15, $16,
			$17, $18, $19, $20, $21
		)`

	_, err = tx.Exec(ctx, query,
		session.ID,
		session.TenantID,
		session.AIHostID,
		session.AIHostConfigID,
		session.Title,
		session.Description,
		session.Platform,
		session.PlatformAccountID,
		nullableString(session.PlatformConnectionID),
		session.Status,
		session.AutoStart,
		session.Priority,
		session.ScheduledStartAt,
		nullableTime(session.ScheduledEndAt),
		metadataJSON,
		nullableString(session.CreatedBy),
		nullableString(session.UpdatedBy),
		session.CreatedAt,
		session.UpdatedAt,
		nullableString(session.CreateIdempotencyKey),
		nullableString(session.CreateRequestHash),
	)
	if err != nil {
		return facebookBindingViolation(err)
	}
	if err := insertSessionCast(ctx, tx, session.Cast); err != nil {
		return err
	}
	if err := insertFacebookProvisioningAudit(ctx, tx, session); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *postgresStreamRepo) DuplicateSession(ctx context.Context, sourceSessionID string, session *domain.StreamSession) error {
	metadataJSON, err := marshalMetadata(session.Metadata)
	if err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if session.CreateIdempotencyKey != "" {
		lockKey := session.TenantID + ":stream-duplicate:" + session.CreateIdempotencyKey
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
			return err
		}
		existingQuery := fmt.Sprintf("SELECT %s FROM stream_sessions WHERE tenant_id = $1 AND create_idempotency_key = $2", sessionColumns)
		existing, err := scanSession(tx.QueryRow(ctx, existingQuery, session.TenantID, session.CreateIdempotencyKey))
		if err == nil {
			if existing.CreateRequestHash != session.CreateRequestHash {
				return domain.ErrIdempotencyConflict
			}
			cast, err := listSessionCastTx(ctx, tx, session.TenantID, existing.ID)
			if err != nil {
				return err
			}
			existing.Cast = cast
			*session = *existing
			return domain.ErrIdempotencyReplay
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}

	var lockedSourceID string
	if err := tx.QueryRow(ctx, `
		SELECT id FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2
		FOR SHARE`, session.TenantID, sourceSessionID).Scan(&lockedSourceID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrSessionNotFound
		}
		return err
	}
	if lockedSourceID == "" {
		return domain.ErrSessionNotFound
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO stream_sessions (
			id, tenant_id, ai_host_id, ai_host_config_id, title, description,
			platform, platform_account_id, platform_connection_id, status, auto_start, priority,
			scheduled_start_at, scheduled_end_at, metadata, created_by,
			updated_by, created_at, updated_at, create_idempotency_key,
			create_request_hash
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11, $12,
			$13, $14, $15, $16,
			$17, $18, $19, $20, $21
		)`,
		session.ID, session.TenantID, session.AIHostID, session.AIHostConfigID,
		session.Title, session.Description, session.Platform, session.PlatformAccountID, nullableString(session.PlatformConnectionID),
		session.Status, session.AutoStart, session.Priority, session.ScheduledStartAt,
		nullableTime(session.ScheduledEndAt), metadataJSON, nullableString(session.CreatedBy),
		nullableString(session.UpdatedBy), session.CreatedAt, session.UpdatedAt,
		nullableString(session.CreateIdempotencyKey), nullableString(session.CreateRequestHash),
	)
	if err != nil {
		return err
	}
	if err := insertSessionCast(ctx, tx, session.Cast); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO stream_session_assets (
			id, tenant_id, session_id, artifact_id, role, sort_order,
			playback_config, attached_by, attached_at
		)
		SELECT gen_random_uuid(), tenant_id, $3, artifact_id, role, sort_order,
			playback_config, $4, $5
		FROM stream_session_assets
		WHERE tenant_id = $1 AND session_id = $2 AND detached_at IS NULL`,
		session.TenantID, sourceSessionID, session.ID, nullableString(session.CreatedBy), session.CreatedAt,
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func validateFacebookSessionBinding(ctx context.Context, tx pgx.Tx, session *domain.StreamSession) error {
	if session.Platform != domain.PlatformFacebook {
		return nil
	}
	var pageID string
	err := tx.QueryRow(ctx, `
		SELECT external_account_id
		FROM platform_connections
		WHERE tenant_id = $1
			AND id = $2
			AND platform = $3
			AND status = 'active'
			AND (token_expires_at IS NULL OR token_expires_at > CURRENT_TIMESTAMP)
		FOR UPDATE`,
		session.TenantID, session.PlatformConnectionID, domain.PlatformFacebook,
	).Scan(&pageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrPlatformBindingDenied
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(pageID) != session.PlatformAccountID {
		return domain.ErrPlatformBindingDenied
	}
	return nil
}

// facebookBindingViolation turns a database binding fence rejection into the
// same intentional client error the transaction-level check returns.
func facebookBindingViolation(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.ConstraintName == "stream_sessions_facebook_connection_required" ||
		pgErr.ConstraintName == "stream_sessions_platform_connection_tenant_fk") {
		return fmt.Errorf("%w: %s", domain.ErrPlatformBindingDenied, pgErr.ConstraintName)
	}
	return err
}

func insertFacebookProvisioningAudit(ctx context.Context, tx pgx.Tx, session *domain.StreamSession) error {
	if session.Platform != domain.PlatformFacebook {
		return nil
	}
	metadataJSON, err := marshalMetadata(map[string]any{
		"platform":               domain.PlatformFacebook,
		"platform_connection_id": session.PlatformConnectionID,
		"page_id":                session.PlatformAccountID,
		"runtime_ready":          false,
		"media_ready":            false,
		"viewer_ready":           false,
		"runnable":               false,
	})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO stream_session_status_events (
			session_id, tenant_id, from_status, to_status, reason, actor_id, metadata, occurred_at
		)
		VALUES ($1, $2, NULL, $3, $4, $5, $6, $7)`,
		session.ID, session.TenantID, session.Status, "facebook_session_provisioned",
		nullableString(session.CreatedBy), metadataJSON, session.CreatedAt,
	)
	return err
}

func (r *postgresStreamRepo) GetSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	query := fmt.Sprintf("SELECT %s FROM stream_sessions WHERE tenant_id = $1 AND id = $2", sessionColumns)
	session, err := scanSession(r.db.QueryRow(ctx, query, tenantID, sessionID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrSessionNotFound
		}
		return nil, err
	}
	cast, err := r.ListSessionCast(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	session.Cast = cast
	return session, nil
}
