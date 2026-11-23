package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// Product intake store: approved claims written from the merchant's ticked facts. Every statement filters by tenant_id and runs in
// a transaction that sets app.current_tenant. The write mirrors ai-host-service's claim create (product row lock, frozen while a
// runtime session uses the product, locale 'vi') but the status is 'approved': the merchant's tick is the approval.

type postgresProductIntakeRepo struct{ db *pgxpool.Pool }

func NewPostgresProductIntakeRepository(db *pgxpool.Pool) domain.ProductIntakeRepository {
	return &postgresProductIntakeRepo{db: db}
}

func (r *postgresProductIntakeRepo) beginTenant(ctx context.Context, tenantID string) (pgx.Tx, error) {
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

// The product editor uses the first variant. Only its VND price can be sent as price_vnd.
const intakeProductPrice = `(SELECT CASE WHEN upper(trim(currency)) IN ('VND', 'VNĐ') THEN price_amount::bigint END
	FROM product_variants WHERE tenant_id = $1 AND product_id = $2 ORDER BY created_at ASC LIMIT 1)`

func (r *postgresProductIntakeRepo) IntakeProduct(ctx context.Context, tenantID, productID string) (*domain.IntakeProduct, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var p domain.IntakeProduct
	err = tx.QueryRow(ctx, `SELECT COALESCE(name, ''), `+intakeProductPrice+`
		FROM product_catalog_items WHERE tenant_id = $1 AND id = $2`, tenantID, productID).Scan(&p.Name, &p.PriceVND)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// A runtime session freezes its products while it is active or starting/stopping (a start or stop that has not moved for 15
// minutes is treated as crashed). Same predicate as ai-host-service productInUse.
const intakeProductFrozen = `
	SELECT EXISTS (
	  SELECT 1 FROM stream_session_products sp
	  JOIN ai_runtime_sessions rs ON rs.tenant_id = sp.tenant_id AND rs.stream_session_id = sp.session_id
	  WHERE sp.tenant_id = $1 AND sp.product_id = $2
	    AND (rs.status = 'active' OR (rs.status IN ('starting', 'stopping') AND rs.updated_at > now() - interval '15 minutes')))`

// busyIntake maps a lock or statement timeout (the product row is held by another writer, or the work ran long) to a retryable
// answer instead of an opaque 500.
func busyIntake(err error) error {
	if err == nil {
		return nil
	}
	if code := pgCode(err); code == "55P03" /* lock_not_available */ || code == "57014" /* query_canceled: statement_timeout */ {
		return domain.ErrIntakeBusy
	}
	return err
}

func (r *postgresProductIntakeRepo) CommitIntakeClaims(ctx context.Context, tenantID, productID, actorID string, facts []domain.IntakeCommitFact) (result *domain.IntakeCommitResult, err error) {
	defer func() { err = busyIntake(err) }()
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM product_catalog_items WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, productID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrIntakeProductNotFound
	}
	if err != nil {
		return nil, err
	}
	var frozen bool
	if err = tx.QueryRow(ctx, intakeProductFrozen, tenantID, productID).Scan(&frozen); err != nil {
		return nil, err
	}
	if frozen {
		return nil, domain.ErrIntakeProductInUse
	}

	rows, err := tx.Query(ctx, `SELECT claim_text FROM product_claims WHERE tenant_id = $1 AND product_id = $2 AND status IN ('approved', 'draft')`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	var existing []string
	for rows.Next() {
		var text string
		if err = rows.Scan(&text); err != nil {
			rows.Close()
			return nil, err
		}
		existing = append(existing, text)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}

	fresh, skipped, err := domain.PlanIntakeCommit(existing, facts)
	if err != nil {
		return nil, err
	}
	result = &domain.IntakeCommitResult{Created: []domain.IntakeCreatedClaim{}, SkippedDuplicates: skipped}
	if len(fresh) > 0 {
		// Read after locking the product so editor updates that acquired the lock first are visible.
		if err := tx.QueryRow(ctx, `SELECT `+intakeProductPrice, tenantID, productID).Scan(&result.PriceVND); err != nil {
			return nil, err
		}
	}
	for _, f := range fresh {
		evidence, merr := json.Marshal(map[string]any{"source": "intake", "origin": f.Origin, "flags": f.Flags, "confirmed_risk": f.ConfirmedRisk})
		if merr != nil {
			return nil, merr
		}
		var claimID string
		err = tx.QueryRow(ctx, `
			INSERT INTO product_claims (tenant_id, product_id, claim_type, claim_text, status, locale, evidence, created_by)
			VALUES ($1, $2, $3, $4, 'approved', 'vi', $5::jsonb, NULLIF($6::text, '')::uuid)
			RETURNING id::text`, tenantID, productID, f.Type, f.Text, string(evidence), actorID).Scan(&claimID)
		if err != nil {
			return nil, err
		}
		result.Created = append(result.Created, domain.IntakeCreatedClaim{ID: claimID, Type: f.Type, Text: f.Text})
	}
	if len(result.Created) > 0 {
		if err = auditAvatar(ctx, tx, tenantID, actorID, "product_intake.commit", "product", productID, "claims:"+strconv.Itoa(len(result.Created))); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}
