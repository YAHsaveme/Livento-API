package repository

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

type DBExecutor interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

type postgresTenantRepo struct {
	db DBExecutor
}

// NewPostgresTenantRepository creates a new postgres-backed tenant repository.
func NewPostgresTenantRepository(db DBExecutor) domain.TenantRepository {
	return &postgresTenantRepo{db: db}
}

func (r *postgresTenantRepo) CreateTenant(ctx context.Context, tenant *domain.Tenant) error {
	query := `
		INSERT INTO tenants (id, name, slug, created_by, config, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`

	_, err := r.db.Exec(ctx, query,
		tenant.ID, tenant.Name, tenant.Slug, tenant.CreatedBy, tenant.Config,
		tenant.CreatedAt, tenant.UpdatedAt,
	)
	return err
}

func (r *postgresTenantRepo) CreateTenantWithOwner(ctx context.Context, tenant *domain.Tenant, member *domain.TenantMember) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	queryTenant := `
		INSERT INTO tenants (id, name, slug, created_by, config, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`

	_, err = tx.Exec(ctx, queryTenant,
		tenant.ID, tenant.Name, tenant.Slug, tenant.CreatedBy, tenant.Config,
		tenant.CreatedAt, tenant.UpdatedAt,
	)
	if err != nil {
		return err
	}

	queryMember := `
		INSERT INTO tenant_members (tenant_id, user_id, role, joined_at)
		VALUES ($1, $2, $3, $4)
		RETURNING id`

	err = tx.QueryRow(ctx, queryMember,
		member.TenantID, member.UserID, member.Role, member.JoinedAt,
	).Scan(&member.ID)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *postgresTenantRepo) GetTenantByID(ctx context.Context, id string) (*domain.Tenant, error) {
	query := `
		SELECT id, name, slug, created_by, config, created_at, updated_at
		FROM tenants WHERE id = $1`

	t := &domain.Tenant{}
	err := r.db.QueryRow(ctx, query, id).Scan(
		&t.ID, &t.Name, &t.Slug, &t.CreatedBy, &t.Config,
		&t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return t, nil
}

func (r *postgresTenantRepo) GetTenantsByUserID(ctx context.Context, userID string) ([]*domain.Tenant, error) {
	query := `
		SELECT t.id, t.name, t.slug, t.created_by, t.config, t.created_at, t.updated_at
		FROM tenants t
		JOIN tenant_members tm ON t.id = tm.tenant_id
		WHERE tm.user_id = $1
		ORDER BY t.created_at DESC`

	rows, err := r.db.Query(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tenants []*domain.Tenant
	for rows.Next() {
		t := &domain.Tenant{}
		if err := rows.Scan(&t.ID, &t.Name, &t.Slug, &t.CreatedBy, &t.Config, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		tenants = append(tenants, t)
	}
	return tenants, rows.Err()
}

func (r *postgresTenantRepo) UpdateTenant(ctx context.Context, tenant *domain.Tenant) error {
	query := `
		UPDATE tenants SET name = $1, slug = $2, config = $3, updated_at = $4
		WHERE id = $5 AND (name IS DISTINCT FROM $1 OR slug IS DISTINCT FROM $2 OR config IS DISTINCT FROM $3)`

	return r.audited(ctx, func(q queryer) error {
		tag, err := q.Exec(ctx, query, tenant.Name, tenant.Slug, tenant.Config, time.Now().UTC(), tenant.ID)
		return noEffectIfNoRows(tag, err) // a workspace deleted meanwhile: nothing changed, so no rename event
	})
}

func (r *postgresTenantRepo) DeleteTenant(ctx context.Context, id string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM tenant_members WHERE tenant_id = $1`, id); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, id); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// --- Member operations ---

func (r *postgresTenantRepo) AddMember(ctx context.Context, member *domain.TenantMember) error {
	query := `
		INSERT INTO tenant_members (tenant_id, user_id, role, joined_at)
		VALUES ($1, $2, $3, $4)
		RETURNING id`

	return r.audited(ctx, func(q queryer) error {
		return q.QueryRow(ctx, query,
			member.TenantID, member.UserID, member.Role, member.JoinedAt,
		).Scan(&member.ID)
	})
}

func (r *postgresTenantRepo) GetMember(ctx context.Context, tenantID, userID string) (*domain.TenantMember, error) {
	query := `
		SELECT tm.id, tm.tenant_id, tm.user_id, tm.role, u.email, u.full_name, u.is_active, tm.joined_at
		FROM tenant_members tm
		JOIN users u ON u.id = tm.user_id
		WHERE tm.tenant_id = $1 AND tm.user_id = $2`

	m := &domain.TenantMember{}
	err := r.db.QueryRow(ctx, query, tenantID, userID).Scan(
		&m.ID, &m.TenantID, &m.UserID, &m.Role, &m.Email, &m.FullName, &m.IsActive, &m.JoinedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return m, nil
}

func (r *postgresTenantRepo) GetMembers(ctx context.Context, tenantID string) ([]*domain.TenantMember, error) {
	query := `
		SELECT tm.id, tm.tenant_id, tm.user_id, tm.role, u.email, u.full_name, u.is_active, tm.joined_at
		FROM tenant_members tm
		JOIN users u ON u.id = tm.user_id
		WHERE tm.tenant_id = $1
		ORDER BY tm.joined_at ASC`

	rows, err := r.db.Query(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []*domain.TenantMember
	for rows.Next() {
		m := &domain.TenantMember{}
		if err := rows.Scan(&m.ID, &m.TenantID, &m.UserID, &m.Role, &m.Email, &m.FullName, &m.IsActive, &m.JoinedAt); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func noEffectIfNoRows(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNoEffect
	}
	return nil
}

func (r *postgresTenantRepo) UpdateMemberRole(ctx context.Context, tenantID, userID, role string) error {
	// role <> $1: re-applying the current role changes nothing and must not be audited
	query := `UPDATE tenant_members SET role = $1 WHERE tenant_id = $2 AND user_id = $3 AND role <> $1`
	return r.audited(ctx, func(q queryer) error {
		tag, err := q.Exec(ctx, query, role, tenantID, userID)
		return noEffectIfNoRows(tag, err)
	})
}

func (r *postgresTenantRepo) RemoveMember(ctx context.Context, tenantID, userID string) error {
	query := `DELETE FROM tenant_members WHERE tenant_id = $1 AND user_id = $2`
	if err := r.audited(ctx, func(q queryer) error {
		tag, err := q.Exec(ctx, query, tenantID, userID)
		return noEffectIfNoRows(tag, err)
	}); err != nil {
		return err
	}
	// Best-effort early cleanup: the removal is already committed, so a failure here must not fail it
	// (the send-time IsClaimValid check in customer-service still drops these emails).
	if err := r.cancelPendingEmails(ctx, tenantID, userID); err != nil {
		slog.Warn("cancel pending member emails failed", "tenant_id", tenantID, "user_id", userID, "error", err)
	}
	return nil
}

// cancelPendingEmails cancels still-pending emails of this user for THIS tenant only. Rows without a tenant
// (password reset, verification), other tenants' rows, sent/sending rows and media_team_ emails are left alone.
func (r *postgresTenantRepo) cancelPendingEmails(ctx context.Context, tenantID, userID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE email_outbox
		SET status = 'cancelled'
		WHERE status = 'pending' AND tenant_id = $1 AND recipient_user_id = $2
		  AND template NOT LIKE 'media\_team\_%'`, tenantID, userID)
	return err
}

func (r *postgresTenantRepo) GetUserByEmail(ctx context.Context, email string) (*domain.DirectoryUser, error) {
	user := &domain.DirectoryUser{}
	err := r.db.QueryRow(ctx, `
		SELECT id, email, full_name, is_active
		FROM users
		WHERE lower(email) = lower($1)`, email).Scan(&user.ID, &user.Email, &user.FullName, &user.IsActive)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return user, nil
}

func (r *postgresTenantRepo) CreateInvitation(ctx context.Context, invitation *domain.WorkspaceInvitation) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE tenant_invitations
		SET status = 'expired', updated_at = $3
		WHERE tenant_id = $1 AND email = lower($2) AND status = 'pending' AND expires_at <= $3`,
		invitation.TenantID, invitation.Email, invitation.CreatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenant_invitations
			(id, tenant_id, email, role, token_hash, status, invited_by, expires_at, created_at, updated_at)
		VALUES ($1, $2, lower($3), $4, $5, 'pending', $6, $7, $8, $8)`,
		invitation.ID, invitation.TenantID, invitation.Email, invitation.Role, invitation.TokenHash,
		invitation.InvitedBy, invitation.ExpiresAt, invitation.CreatedAt); err != nil {
		return err
	}
	if err := writeAuditFromContext(ctx, tx, ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *postgresTenantRepo) ListInvitations(ctx context.Context, tenantID string) ([]*domain.WorkspaceInvitation, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, tenant_id, email, role, status, invited_by, expires_at, accepted_at, created_at
		FROM tenant_invitations
		WHERE tenant_id = $1 AND status = 'pending' AND expires_at > now()
		ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	invitations := make([]*domain.WorkspaceInvitation, 0)
	for rows.Next() {
		invitation := &domain.WorkspaceInvitation{}
		if err := rows.Scan(&invitation.ID, &invitation.TenantID, &invitation.Email, &invitation.Role,
			&invitation.Status, &invitation.InvitedBy, &invitation.ExpiresAt, &invitation.AcceptedAt, &invitation.CreatedAt); err != nil {
			return nil, err
		}
		invitations = append(invitations, invitation)
	}
	return invitations, rows.Err()
}

func (r *postgresTenantRepo) RevokeInvitation(ctx context.Context, tenantID, invitationID string) error {
	return r.audited(ctx, func(q queryer) error {
		tag, err := q.Exec(ctx, `
		UPDATE tenant_invitations
		SET status = 'revoked', updated_at = now()
		WHERE id = $1 AND tenant_id = $2 AND status = 'pending'`, invitationID, tenantID)
		return noEffectIfNoRows(tag, err)
	})
}

func (r *postgresTenantRepo) AcceptInvitation(ctx context.Context, tokenHash []byte, email, userID string, now time.Time) (*domain.TenantMember, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var invitationID, tenantID, role string
	err = tx.QueryRow(ctx, `
		SELECT id, tenant_id, role
		FROM tenant_invitations
		WHERE token_hash = $1 AND lower(email) = lower($2) AND status = 'pending' AND expires_at > $3
		FOR UPDATE`, tokenHash, email, now).Scan(&invitationID, &tenantID, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO tenant_members (tenant_id, user_id, role, joined_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, user_id) DO NOTHING`, tenantID, userID, role, now); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tenant_invitations
		SET status = 'accepted', accepted_by = $1, accepted_at = $2, updated_at = $2
		WHERE id = $3`, userID, now, invitationID); err != nil {
		return nil, err
	}

	member := &domain.TenantMember{}
	err = tx.QueryRow(ctx, `
		SELECT tm.id, tm.tenant_id, tm.user_id, tm.role, u.email, u.full_name, u.is_active, tm.joined_at
		FROM tenant_members tm JOIN users u ON u.id = tm.user_id
		WHERE tm.tenant_id = $1 AND tm.user_id = $2`, tenantID, userID).Scan(
		&member.ID, &member.TenantID, &member.UserID, &member.Role,
		&member.Email, &member.FullName, &member.IsActive, &member.JoinedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := writeAuditFromContext(ctx, tx, tenantID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return member, nil
}

func (r *postgresTenantRepo) TransferOwnership(ctx context.Context, tenantID, currentOwnerID, targetUserID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE tenant_members SET role = $1
		WHERE tenant_id = $2 AND user_id = $3 AND role = $4`,
		domain.RoleAdmin, tenantID, currentOwnerID, domain.RoleOwner)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	tag, err = tx.Exec(ctx, `
		UPDATE tenant_members SET role = $1
		WHERE tenant_id = $2 AND user_id = $3 AND role <> $1`,
		domain.RoleOwner, tenantID, targetUserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	if err := writeAuditFromContext(ctx, tx, ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
