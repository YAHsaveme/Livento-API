package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/tenant-service/internal/domain"
)

func (r *postgresTenantRepo) GetProfile(ctx context.Context, tenantID string) (*domain.TenantProfile, error) {
	p := &domain.TenantProfile{}
	var updatedBy *string
	err := r.db.QueryRow(ctx, `
		SELECT tenant_id, legal_name, tax_id, phone, address, contact_email, logo_url, updated_by, updated_at
		FROM tenant_profiles WHERE tenant_id = $1`, tenantID).Scan(
		&p.TenantID, &p.LegalName, &p.TaxID, &p.Phone, &p.Address, &p.ContactEmail, &p.LogoURL, &updatedBy, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if updatedBy != nil {
		p.UpdatedBy = *updatedBy
	}
	return p, nil
}

// SaveProfileAudited upserts the profile and writes ONE audit event naming only the fields that changed, in the
// same transaction. Nothing changed means no write and no event.
func (r *postgresTenantRepo) SaveProfileAudited(ctx context.Context, next *domain.TenantProfile) (*domain.TenantProfile, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// Serialize concurrent edits of the same tenant's profile (the row may not exist yet).
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('tenant_profile:' || $1::text, 0))`, next.TenantID); err != nil {
		return nil, err
	}
	var prev domain.TenantProfile
	existed := true
	err = tx.QueryRow(ctx, `SELECT legal_name, tax_id, phone, address, contact_email FROM tenant_profiles WHERE tenant_id = $1`, next.TenantID).
		Scan(&prev.LegalName, &prev.TaxID, &prev.Phone, &prev.Address, &prev.ContactEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		existed = false
	} else if err != nil {
		return nil, err
	}

	changed := changedProfileFields(&prev, next)
	if existed && len(changed) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return r.GetProfile(ctx, next.TenantID)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO tenant_profiles (tenant_id, legal_name, tax_id, phone, address, contact_email, updated_by, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (tenant_id) DO UPDATE SET legal_name = EXCLUDED.legal_name, tax_id = EXCLUDED.tax_id,
		  phone = EXCLUDED.phone, address = EXCLUDED.address, contact_email = EXCLUDED.contact_email,
		  updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
		next.TenantID, next.LegalName, next.TaxID, next.Phone, next.Address, next.ContactEmail, next.UpdatedBy, time.Now().UTC()); err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO tenant_audit_events (tenant_id, actor_user_id, action, target_type, target_id, changed_fields)
			VALUES ($1,$2,'profile.update','tenant_profile',$3,$4)`, next.TenantID, next.UpdatedBy, next.TenantID, changed); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.GetProfile(ctx, next.TenantID)
}

// changedProfileFields names the fields that differ; values are never recorded (tax id, phone are personal data).
func changedProfileFields(prev, next *domain.TenantProfile) []string {
	changed := []string{}
	for _, f := range []struct{ name, a, b string }{
		{"legal_name", prev.LegalName, next.LegalName},
		{"tax_id", prev.TaxID, next.TaxID},
		{"phone", prev.Phone, next.Phone},
		{"address", prev.Address, next.Address},
		{"contact_email", prev.ContactEmail, next.ContactEmail},
	} {
		if f.a != f.b {
			changed = append(changed, f.name)
		}
	}
	return changed
}

// errNoEffect is returned by a change that matched no row: nothing is audited because nothing happened.
var errNoEffect = errors.New("change matched no row")

// queryer is what both the pool and a transaction offer.
type queryer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// audited runs the change and, when the context carries an audit event, writes the event in the same
// transaction. Without an event it runs the change directly (used by callers that audit nothing).
func (r *postgresTenantRepo) audited(ctx context.Context, change func(q queryer) error) error {
	if domain.AuditFrom(ctx) == nil {
		if err := change(r.db); err != nil && !errors.Is(err, errNoEffect) {
			return err
		}
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := change(tx); err != nil {
		if errors.Is(err, errNoEffect) {
			return nil // nothing changed (already gone / not pending): no event, the caller's request stays idempotent
		}
		return err
	}
	if err := writeAuditFromContext(ctx, tx, ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// writeAuditFromContext inserts the event attached to ctx (if any). tenantID fills an event that could not know
// its tenant before the transaction (accepting an invitation).
func writeAuditFromContext(ctx context.Context, q queryer, tenantID string) error {
	event := domain.AuditFrom(ctx)
	if event == nil {
		return nil
	}
	e := *event
	if e.TenantID == "" {
		e.TenantID = tenantID
	}
	return insertAudit(ctx, q, &e)
}

func insertAudit(ctx context.Context, q queryer, e *domain.AuditEvent) error {
	var actor any
	if e.ActorUserID != "" {
		actor = e.ActorUserID
	}
	fields := e.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	_, err := q.Exec(ctx, `
		INSERT INTO tenant_audit_events (tenant_id, actor_user_id, action, target_type, target_id, changed_fields)
		VALUES ($1,$2,$3,$4,$5,$6)`, e.TenantID, actor, e.Action, e.TargetType, e.TargetID, fields)
	return err
}

func (r *postgresTenantRepo) RecordAudit(ctx context.Context, e *domain.AuditEvent) error {
	return insertAudit(ctx, r.db, e)
}

// ListAuditEvents pages newest first. `before` is the id of the last event of the previous page ("" for the first
// page); an unknown id, or one of another tenant, yields an empty page.
func (r *postgresTenantRepo) ListAuditEvents(ctx context.Context, tenantID string, limit int, before string) ([]*domain.AuditEvent, error) {
	var cursor any // NULL for the first page, so the uuid cast below is never applied to ''
	if before != "" {
		cursor = before
	}
	rows, err := r.db.Query(ctx, `
		SELECT e.id, e.tenant_id, COALESCE(e.actor_user_id::text,''), e.action, e.target_type, e.target_id, e.changed_fields, e.created_at
		FROM tenant_audit_events e
		WHERE e.tenant_id = $1
		  AND ($3::uuid IS NULL OR (e.created_at, e.id) < (SELECT b.created_at, b.id FROM tenant_audit_events b WHERE b.id = $3::uuid AND b.tenant_id = $1))
		ORDER BY e.created_at DESC, e.id DESC
		LIMIT $2`, tenantID, limit, cursor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []*domain.AuditEvent{}
	for rows.Next() {
		e := &domain.AuditEvent{}
		if err := rows.Scan(&e.ID, &e.TenantID, &e.ActorUserID, &e.Action, &e.TargetType, &e.TargetID, &e.ChangedFields, &e.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
