package repository

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// BYOK avatar store (migration 000098). Every statement filters by tenant_id and runs in a transaction that sets
// app.current_tenant, so the connection table works for the owning service role and for a tenant-scoped non-owner role.
// The secret columns are read by exactly one query (GetAvatarConnectionSecret); list/get never select them.

type postgresAvatarConnectionRepo struct{ db *pgxpool.Pool }

// the paid-only gate wires this by type assertion; a renamed method must fail the build, not silently disable BYOK.
var _ interface {
	TenantHasPaidPlan(ctx context.Context, tenantID string) (bool, error)
} = (*postgresAvatarConnectionRepo)(nil)

func NewPostgresAvatarConnectionRepository(db *pgxpool.Pool) domain.AvatarConnectionRepository {
	return &postgresAvatarConnectionRepo{db: db}
}

func (r *postgresAvatarConnectionRepo) beginTenant(ctx context.Context, tenantID string) (pgx.Tx, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true), set_config('lock_timeout', '2s', true),
		set_config('statement_timeout', '5s', true)`, tenantID); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// audit writes one tenant audit event in the caller's transaction. Never carries a secret.
func auditAvatar(ctx context.Context, tx pgx.Tx, tenantID, actorID, action, targetType, targetID string, fields ...string) error {
	if fields == nil {
		fields = []string{}
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO tenant_audit_events (tenant_id, actor_user_id, action, target_type, target_id, changed_fields)
		VALUES ($1, NULLIF($2, '')::uuid, $3, $4, $5, $6)`, tenantID, actorID, action, targetType, targetID, fields)
	return err
}

// TenantHasPaidPlan: BYOK avatar is paid-only. Paid = EITHER an active subscription to a priced plan (amount_vnd > 0, period not
// ended, same predicate shape as ListVisibleAvatarCatalog) OR a PAID credit-pack order (priced top-up, PayOS settled) whose credit
// lot still has minutes left and has not expired. The lot is tied to the order by grant_key, so credit granted by an admin (no
// paid order) and the free allowance never count.
func (r *postgresAvatarConnectionRepo) TenantHasPaidPlan(ctx context.Context, tenantID string) (bool, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var paid bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM customer_subscriptions s
			JOIN service_plans p ON p.id = s.plan_id
			WHERE s.tenant_id = $1 AND s.status = 'active'
			  AND (s.current_period_end IS NULL OR s.current_period_end > CURRENT_TIMESTAMP)
			  AND p.product_kind = 'plan' AND p.amount_vnd > 0)
			OR EXISTS (
				SELECT 1 FROM payment_orders po
				JOIN live_credit_lots l ON l.tenant_id = po.tenant_id AND l.grant_key = po.grant_key
				WHERE po.tenant_id = $1 AND po.status = 'paid' AND po.product_kind = 'topup' AND po.amount_vnd > 0
				  AND l.remaining_ms > 0 AND (l.expires_at IS NULL OR l.expires_at > CURRENT_TIMESTAMP))`, tenantID).Scan(&paid)
	if err != nil {
		return false, fmt.Errorf("check paid plan: %w", err)
	}
	return paid, nil
}

const connectionColumns = `id::text, provider, label, secret_hint, status, last_checked_at, last_check_code, created_at`

func scanConnection(row rowScanner) (*domain.AvatarConnection, error) {
	var c domain.AvatarConnection
	if err := row.Scan(&c.ID, &c.Provider, &c.Label, &c.SecretHint, &c.Status, &c.LastCheckedAt, &c.LastCheckCode, &c.CreatedAt); err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *postgresAvatarConnectionRepo) ListAvatarConnections(ctx context.Context, tenantID string) ([]*domain.AvatarConnection, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT `+connectionColumns+` FROM tenant_avatar_connections
		WHERE tenant_id = $1 AND deleted_at IS NULL ORDER BY created_at ASC, id ASC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list avatar connections: %w", err)
	}
	defer rows.Close()
	out := make([]*domain.AvatarConnection, 0)
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, fmt.Errorf("scan avatar connection: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *postgresAvatarConnectionRepo) GetAvatarConnection(ctx context.Context, tenantID, connectionID string) (*domain.AvatarConnection, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	c, err := scanConnection(tx.QueryRow(ctx, `SELECT `+connectionColumns+` FROM tenant_avatar_connections
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL`, tenantID, connectionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	return c, err
}

func (r *postgresAvatarConnectionRepo) CreateAvatarConnection(ctx context.Context, tenantID, actorID string, conn *domain.AvatarConnection, ciphertext []byte, keyID string) error {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = tx.QueryRow(ctx, `
		INSERT INTO tenant_avatar_connections (id, tenant_id, provider, label, secret_ciphertext, secret_key_id, secret_hint, status, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'unverified', NULLIF($8, '')::uuid)
		RETURNING status, created_at`,
		conn.ID, tenantID, conn.Provider, conn.Label, ciphertext, keyID, conn.SecretHint, actorID).Scan(&conn.Status, &conn.CreatedAt)
	if err != nil {
		if pgCode(err) == "AC001" {
			return domain.ErrAvatarConnectionLimit
		}
		return fmt.Errorf("create avatar connection: %w", err)
	}
	if err := auditAvatar(ctx, tx, tenantID, actorID, "avatar_connection.create", "avatar_connection", conn.ID, "provider:"+conn.Provider); err != nil {
		return fmt.Errorf("audit avatar connection create: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *postgresAvatarConnectionRepo) GetAvatarConnectionSecret(ctx context.Context, tenantID, connectionID string) (*domain.AvatarConnectionSecret, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out := &domain.AvatarConnectionSecret{TenantID: tenantID}
	err = tx.QueryRow(ctx, `SELECT `+connectionColumns+`, secret_ciphertext, secret_key_id FROM tenant_avatar_connections
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL AND status <> 'revoked'`, tenantID, connectionID).Scan(
		&out.ID, &out.Provider, &out.Label, &out.SecretHint, &out.Status, &out.LastCheckedAt, &out.LastCheckCode, &out.CreatedAt,
		&out.Ciphertext, &out.KeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get avatar connection secret: %w", err)
	}
	return out, nil
}

func (r *postgresAvatarConnectionRepo) RecordAvatarConnectionCheck(ctx context.Context, tenantID, actorID, connectionID, status, code string) (time.Time, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var at time.Time
	err = tx.QueryRow(ctx, `
		UPDATE tenant_avatar_connections
		SET status = COALESCE(NULLIF($3, ''), status), last_check_code = $4, last_checked_at = now()
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING last_checked_at`, tenantID, connectionID, status, code).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, domain.ErrAvatarConnectionNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("record avatar connection check: %w", err)
	}
	if err := auditAvatar(ctx, tx, tenantID, actorID, "avatar_connection.check", "avatar_connection", connectionID, "code:"+code); err != nil {
		return time.Time{}, fmt.Errorf("audit avatar connection check: %w", err)
	}
	return at, tx.Commit(ctx)
}

func (r *postgresAvatarConnectionRepo) DeleteAvatarConnection(ctx context.Context, tenantID, actorID, connectionID string) (int, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var provider string
	err = tx.QueryRow(ctx, `
		UPDATE tenant_avatar_connections
		SET deleted_at = now(), status = 'revoked', secret_ciphertext = NULL, secret_key_id = NULL, secret_hint = ''
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL
		RETURNING provider`, tenantID, connectionID).Scan(&provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrAvatarConnectionNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("delete avatar connection: %w", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE avatar_catalog SET status = 'hidden'
		WHERE owner_tenant_id = $1 AND connection_id = $2 AND status = 'active'`, tenantID, connectionID)
	if err != nil {
		return 0, fmt.Errorf("hide avatars of a deleted connection: %w", err)
	}
	if err := auditAvatar(ctx, tx, tenantID, actorID, "avatar_connection.delete", "avatar_connection", connectionID, "provider:"+provider); err != nil {
		return 0, fmt.Errorf("audit avatar connection delete: %w", err)
	}
	return int(tag.RowsAffected()), tx.Commit(ctx)
}

// ---- custom (BYOK) avatars ----

const byokAvatarColumns = `a.id::text, a.slug, a.display_name, a.gender, a.language, a.provider, a.provider_ref, a.avatar_params, a.connection_id::text,
	COALESCE(a.thumbnail_url, ''), COALESCE(a.suggested_voice_id, ''), a.sample_line, a.status, a.created_at,
	c.deleted_at IS NOT NULL, COALESCE(c.status, '')`

const byokAvatarFrom = ` FROM avatar_catalog a LEFT JOIN tenant_avatar_connections c ON c.id = a.connection_id AND c.tenant_id = a.owner_tenant_id`

func scanByokAvatar(row rowScanner) (*domain.ByokAvatar, error) {
	var a domain.ByokAvatar
	var connDeleted bool
	var connStatus string
	var params []byte
	if err := row.Scan(&a.ID, &a.Slug, &a.DisplayName, &a.Gender, &a.Language, &a.Provider, &a.AvatarID, &params, &a.ConnectionID,
		&a.ThumbnailURL, &a.SuggestedVoiceID, &a.SampleLine, &a.Status, &a.CreatedAt, &connDeleted, &connStatus); err != nil {
		return nil, err
	}
	var perr error
	if a.AvatarParams, perr = decodeAvatarParams(params); perr != nil {
		return nil, perr
	}
	switch {
	case connDeleted:
		a.UnavailableReason = "connection_deleted"
	case connStatus == domain.AvatarConnectionInvalid:
		a.UnavailableReason = "connection_invalid"
	case a.Status == "retired":
		a.UnavailableReason = "avatar_retired"
	case a.Status != "active":
		a.UnavailableReason = "avatar_hidden"
	}
	a.Available = a.UnavailableReason == ""
	return &a, nil
}

func (r *postgresAvatarConnectionRepo) ListByokAvatars(ctx context.Context, tenantID string) ([]*domain.ByokAvatar, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT `+byokAvatarColumns+byokAvatarFrom+`
		WHERE a.owner_tenant_id = $1 AND a.connection_id IS NOT NULL AND a.status <> 'retired'
		ORDER BY a.created_at DESC, a.id DESC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list custom avatars: %w", err)
	}
	defer rows.Close()
	out := make([]*domain.ByokAvatar, 0)
	for rows.Next() {
		a, err := scanByokAvatar(rows)
		if err != nil {
			return nil, fmt.Errorf("scan custom avatar: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func newByokSlug(tenantID string) (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	prefix := tenantID
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	return "byok-" + prefix + "-" + hex.EncodeToString(b), nil
}

func (r *postgresAvatarConnectionRepo) getByokAvatar(ctx context.Context, tx pgx.Tx, tenantID, avatarID string) (*domain.ByokAvatar, error) {
	a, err := scanByokAvatar(tx.QueryRow(ctx, `SELECT `+byokAvatarColumns+byokAvatarFrom+`
		WHERE a.owner_tenant_id = $1 AND a.id = $2 AND a.connection_id IS NOT NULL AND a.status <> 'retired'`, tenantID, avatarID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrBYOKAvatarNotFound
	}
	return a, err
}

func (r *postgresAvatarConnectionRepo) CreateByokAvatar(ctx context.Context, tenantID, actorID string, in domain.NewByokAvatar) (*domain.ByokAvatar, error) {
	slug, err := newByokSlug(tenantID)
	if err != nil {
		return nil, err
	}
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	// The provider (and so the kind) comes from the connection row itself, so an avatar can never claim another provider.
	err = tx.QueryRow(ctx, `
		INSERT INTO avatar_catalog (slug, display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id,
			sample_line, tier, status, sort_order, owner_tenant_id, connection_id, avatar_params)
		SELECT $3, $4, $5, $6, NULLIF($7, ''),
			CASE c.provider WHEN 'simli' THEN 'simli_face' WHEN 'bithuman' THEN 'bithuman_agent'
				WHEN 'beyondpresence' THEN 'beyondpresence_avatar' WHEN 'tavus' THEN 'tavus_face' WHEN 'anam' THEN 'anam_avatar'
				WHEN 'runway' THEN 'runway_avatar' ELSE 'lemonslice_agent' END,
			$8, NULLIF($9, ''), $10, 'standard', 'active', 1000, c.tenant_id, c.id, $11::jsonb
		FROM tenant_avatar_connections c
		WHERE c.id = $2 AND c.tenant_id = $1 AND c.deleted_at IS NULL
		FOR UPDATE OF c
		RETURNING id::text`,
		tenantID, in.ConnectionID, slug, in.DisplayName, in.Gender, in.Language, in.ThumbnailURL, in.AvatarID, in.SuggestedVoiceID, in.SampleLine, encodeAvatarParams(in.AvatarParams)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	if err != nil {
		if pgCode(err) == "23505" {
			return nil, domain.ErrBYOKAvatarDuplicate
		}
		return nil, fmt.Errorf("create custom avatar: %w", err)
	}
	if err := auditAvatar(ctx, tx, tenantID, actorID, "byok_avatar.create", "avatar", id); err != nil {
		return nil, fmt.Errorf("audit custom avatar create: %w", err)
	}
	out, err := r.getByokAvatar(ctx, tx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (r *postgresAvatarConnectionRepo) UpdateByokAvatar(ctx context.Context, tenantID, actorID, avatarID string, p domain.ByokAvatarPatch) (*domain.ByokAvatar, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := r.getByokAvatar(ctx, tx, tenantID, avatarID); err != nil {
		return nil, err
	}
	if p.ConnectionID != nil {
		var provider string
		err := tx.QueryRow(ctx, `SELECT provider FROM tenant_avatar_connections WHERE id = $1 AND tenant_id = $2 AND deleted_at IS NULL FOR UPDATE`,
			*p.ConnectionID, tenantID).Scan(&provider)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrAvatarConnectionNotFound
		}
		if err != nil {
			return nil, err
		}
	}
	// Column grants and triggers decide the rest: a referenced avatar keeps its provider reference (AV001), a connection of
	// another tenant or provider violates the composite foreign key.
	_, err = tx.Exec(ctx, `
		UPDATE avatar_catalog SET
			display_name = COALESCE($3, display_name),
			gender = COALESCE($4, gender),
			thumbnail_url = CASE WHEN $5::text IS NULL THEN thumbnail_url ELSE NULLIF($5, '') END,
			suggested_voice_id = CASE WHEN $6::text IS NULL THEN suggested_voice_id ELSE NULLIF($6, '') END,
			sample_line = COALESCE($7, sample_line),
			provider_ref = COALESCE($8, provider_ref),
			connection_id = COALESCE($9::uuid, connection_id),
			avatar_params = COALESCE($10::jsonb, avatar_params),
			-- re-activate only an avatar hidden BECAUSE of its old connection (deleted or rejected), never one a platform admin hid
			status = CASE WHEN $9::uuid IS NOT NULL AND status = 'hidden' AND EXISTS (
				SELECT 1 FROM tenant_avatar_connections oc WHERE oc.id = avatar_catalog.connection_id AND oc.tenant_id = avatar_catalog.owner_tenant_id
				AND (oc.deleted_at IS NOT NULL OR oc.status = 'invalid')) THEN 'active' ELSE status END
		WHERE owner_tenant_id = $1 AND id = $2 AND connection_id IS NOT NULL AND status <> 'retired'`,
		tenantID, avatarID, p.DisplayName, p.Gender, p.ThumbnailURL, p.SuggestedVoiceID, p.SampleLine, p.AvatarID, p.ConnectionID, patchAvatarParams(p.AvatarParams))
	if err != nil {
		switch pgCode(err) {
		case "AV001":
			return nil, domain.ErrBYOKAvatarInUse
		case "23505":
			return nil, domain.ErrBYOKAvatarDuplicate
		case "23503":
			return nil, fmt.Errorf("%w: connection does not match the avatar provider", domain.ErrValidation)
		}
		return nil, fmt.Errorf("update custom avatar: %w", err)
	}
	if err := auditAvatar(ctx, tx, tenantID, actorID, "byok_avatar.update", "avatar", avatarID); err != nil {
		return nil, fmt.Errorf("audit custom avatar update: %w", err)
	}
	out, err := r.getByokAvatar(ctx, tx, tenantID, avatarID)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (r *postgresAvatarConnectionRepo) RetireByokAvatar(ctx context.Context, tenantID, actorID, avatarID string) error {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE avatar_catalog SET status = 'retired'
		WHERE owner_tenant_id = $1 AND id = $2 AND connection_id IS NOT NULL AND status <> 'retired'`, tenantID, avatarID)
	if err != nil {
		return fmt.Errorf("retire custom avatar: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrBYOKAvatarNotFound
	}
	if err := auditAvatar(ctx, tx, tenantID, actorID, "byok_avatar.retire", "avatar", avatarID); err != nil {
		return fmt.Errorf("audit custom avatar retire: %w", err)
	}
	return tx.Commit(ctx)
}

// encodeAvatarParams: the jsonb value for an insert; nil means the empty object.
func encodeAvatarParams(p map[string]string) string {
	if len(p) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(p) // a string map cannot fail to marshal
	return string(b)
}

// patchAvatarParams: nil leaves the column unchanged (SQL NULL), a non-nil map replaces it.
func patchAvatarParams(p map[string]string) *string {
	if p == nil {
		return nil
	}
	s := encodeAvatarParams(p)
	return &s
}

func decodeAvatarParams(raw []byte) (map[string]string, error) {
	out := map[string]string{}
	if len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode avatar_params: %w", err)
	}
	return out, nil
}
