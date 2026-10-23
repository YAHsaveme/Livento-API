package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type ProductConsentRepository struct{ db *pgxpool.Pool }

func (r *ProductConsentRepository) Coverage(ctx context.Context) (domain.ProductConsentCoverage, error) {
	c := domain.ProductConsentCoverage{Availability: "available", Scope: "current_active_accounts", AsOf: time.Now().UTC()}
	err := r.db.QueryRow(ctx, `SELECT granted_users,total_users FROM studio_product_usage_consent_coverage()`).Scan(&c.GrantedUsers, &c.TotalUsers)
	return c, err
}
func NewProductConsentRepository(db *pgxpool.Pool) *ProductConsentRepository {
	return &ProductConsentRepository{db}
}

func (r *ProductConsentRepository) userTx(ctx context.Context, user string) (pgx.Tx, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, user); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}
func readProductConsent(ctx context.Context, tx pgx.Tx, user, lock string) (domain.ProductConsent, error) {
	c := domain.ProductConsent{Status: "unset", PolicyVersion: domain.ProductUsagePolicyVersion}
	err := tx.QueryRow(ctx, `SELECT status,policy_version,updated_at FROM studio_product_usage_consents WHERE user_id=$1 `+lock, user).Scan(&c.Status, &c.PolicyVersion, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	return c, err
}
func (r *ProductConsentRepository) Consent(ctx context.Context, user string) (domain.ProductConsent, error) {
	tx, err := r.userTx(ctx, user)
	if err != nil {
		return domain.ProductConsent{}, err
	}
	defer tx.Rollback(ctx)
	return readProductConsent(ctx, tx, user, "")
}
func (r *ProductConsentRepository) SetConsent(ctx context.Context, user, status, version string) (domain.ProductConsent, error) {
	tx, err := r.userTx(ctx, user)
	if err != nil {
		return domain.ProductConsent{}, err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO studio_product_usage_consents(user_id,status,policy_version) VALUES($1,$2,$3)
 ON CONFLICT(user_id) DO UPDATE SET status=EXCLUDED.status,policy_version=EXCLUDED.policy_version,updated_at=clock_timestamp() WHERE studio_product_usage_consents.status IS DISTINCT FROM EXCLUDED.status OR studio_product_usage_consents.policy_version IS DISTINCT FROM EXCLUDED.policy_version`, user, status, version)
	if err != nil {
		return domain.ProductConsent{}, err
	}
	c, err := readProductConsent(ctx, tx, user, "")
	if err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}
func (r *ProductConsentRepository) WithGranted(ctx context.Context, user string, write func(time.Time) error) error {
	tx, err := r.userTx(ctx, user)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	c, err := readProductConsent(ctx, tx, user, "FOR UPDATE")
	if err != nil {
		return err
	}
	if c.Status != "granted" || c.PolicyVersion != domain.ProductUsagePolicyVersion || c.UpdatedAt == nil {
		return domain.ErrProductConsentRequired
	}
	if err = write(*c.UpdatedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
