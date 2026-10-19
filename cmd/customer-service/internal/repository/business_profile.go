package repository

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"time"
)

func (r *PostgresRepository) AdminSession(ctx context.Context, jti, subject string, now time.Time) (bool, error) {
	return admincommand.CheckSession(r.db)(ctx, jti, subject, now)
}

func (r *PostgresRepository) BusinessProfile(ctx context.Context, id string) (domain.BusinessProfile, error) {
	p := domain.UnknownBusinessProfile()
	var exists bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.tenants WHERE id=$1::uuid)`, id).Scan(&exists); err != nil {
		return p, err
	}
	if !exists {
		return p, admincommand.ErrNotFound
	}
	err := r.db.QueryRow(ctx, `SELECT account_kind,organization_kind,operating_scale,provenance,version,updated_at FROM public.customer_business_profiles WHERE tenant_id=$1::uuid`, id).Scan(&p.AccountKind, &p.OrganizationKind, &p.OperatingScale, &p.Provenance, &p.Version, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UnknownBusinessProfile(), nil
	}
	return p, err
}
func (r *PostgresRepository) ChangeBusinessProfile(ctx context.Context, a admincommand.Actor, id, key string, in domain.BusinessProfileChange) (json.RawMessage, error) {
	if in.Validate() != nil {
		return nil, admincommand.ErrInvalid
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	result, err := admincommand.Execute(ctx, tx, a, key, id, "business_profile", in.Purpose, in, func() (any, error) {
		// Parent lock also serializes creation of an absent version-zero profile.
		var target string
		err := tx.QueryRow(ctx, `SELECT id::text FROM public.tenants WHERE id=$1::uuid FOR UPDATE`, id).Scan(&target)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, admincommand.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		p := domain.UnknownBusinessProfile()
		err = tx.QueryRow(ctx, `SELECT version FROM public.customer_business_profiles WHERE tenant_id=$1::uuid`, id).Scan(&p.Version)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if p.Version != *in.ExpectedVersion {
			return nil, admincommand.ErrConflict
		}
		p = in.BusinessProfile
		err = tx.QueryRow(ctx, `INSERT INTO public.customer_business_profiles(tenant_id,account_kind,organization_kind,operating_scale,provenance) VALUES($1::uuid,$2,$3,$4,$5)
   ON CONFLICT(tenant_id) DO UPDATE SET account_kind=EXCLUDED.account_kind,organization_kind=EXCLUDED.organization_kind,operating_scale=EXCLUDED.operating_scale,provenance=EXCLUDED.provenance,version=customer_business_profiles.version+1,updated_at=clock_timestamp()
   RETURNING version,updated_at`, id, p.AccountKind, p.OrganizationKind, p.OperatingScale, p.Provenance).Scan(&p.Version, &p.UpdatedAt)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}
