package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

// Every statement filters by tenant_id itself. The database role used in the dev environment is a
// superuser, so row-level security is not a safety net here.
type postgresProductRepo struct {
	db *pgxpool.Pool
}

func NewPostgresProductRepository(db *pgxpool.Pool) domain.ProductRepository {
	return &postgresProductRepo{db: db}
}

const productSelect = `
	SELECT p.id::text, COALESCE(p.sku, ''), p.name, p.short_description, p.description,
	       COALESCE(p.brand, ''), COALESCE(p.brand_pronunciation, ''), COALESCE(p.category, ''), p.status,
	       COALESCE(v.price_amount, 0)::bigint, COALESCE(v.inventory_quantity, 0),
	       (SELECT count(*) FROM product_claims c WHERE c.tenant_id = p.tenant_id AND c.product_id = p.id AND c.status = 'approved'),
	       (SELECT count(*) FROM product_claims c WHERE c.tenant_id = p.tenant_id AND c.product_id = p.id AND c.status = 'draft'),
	       p.created_at, p.updated_at
	FROM product_catalog_items p
	LEFT JOIN LATERAL (
		SELECT price_amount, inventory_quantity FROM product_variants
		WHERE tenant_id = p.tenant_id AND product_id = p.id
		ORDER BY created_at ASC LIMIT 1
	) v ON TRUE`

func scanProduct(row pgx.Row, tenantID string) (*domain.Product, error) {
	p := &domain.Product{TenantID: tenantID}
	err := row.Scan(&p.ID, &p.SKU, &p.Name, &p.ShortDescription, &p.Description, &p.Brand, &p.BrandPronunciation, &p.Category,
		&p.Status, &p.PriceVND, &p.Stock, &p.ApprovedClaims, &p.PendingClaims, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// ai_summary is deliberately never written: ai-connector falls back to it as an "allowed claim" when a
// product has no approved claims, which would let unreviewed wording reach the AI.

// A runtime session freezes its products while it is active, and while a start or stop is in flight.
// A start or stop that has not moved for 15 minutes is treated as crashed so it cannot lock products forever.
const runtimeFreezing = `(rs.status = 'active' OR (rs.status IN ('starting', 'stopping') AND rs.updated_at > now() - interval '15 minutes'))`

type execer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// lockProduct serialises writers of one product and proves it belongs to the workspace.
func lockProduct(ctx context.Context, tx execer, tenantID, productID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM product_catalog_items WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, productID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrProductNotFound
	}
	return err
}

// Once a session started preparing content (a runtime session exists and is not finished), its facts
// were snapshotted and approved, so the product behind them must not change under it.
func productInUse(ctx context.Context, tx execer, tenantID, productID string) error {
	var used bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
		  SELECT 1 FROM stream_session_products sp
		  JOIN ai_runtime_sessions rs ON rs.tenant_id = sp.tenant_id AND rs.stream_session_id = sp.session_id
		  WHERE sp.tenant_id = $1 AND sp.product_id = $2 AND `+runtimeFreezing+`)`,
		tenantID, productID).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return domain.ErrProductInUse
	}
	return nil
}

func isUnique(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// brandPronunciationRefused maps the migration 000096 CHECK (a pronunciation needs a brand) to a 400. The pair is
// validated before the write; this is the database backstop for a writer that skipped that validation.
func brandPronunciationRefused(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName == "product_catalog_items_brand_pronunciation_check" {
		return fmt.Errorf("%w: Hãy nhập tên thương hiệu trước khi nhập cách đọc thương hiệu", domain.ErrProductInvalid)
	}
	return err
}

func (r *postgresProductRepo) CreateProduct(ctx context.Context, tenantID, actorID string, in domain.ProductInput) (*domain.Product, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO product_catalog_items
		  (tenant_id, sku, name, short_description, description, brand, category, status, language, ai_visibility, created_by, brand_pronunciation)
		VALUES ($1, NULLIF($2::text, ''), $3, COALESCE($4::text, ''), COALESCE($5::text, ''),
		        NULLIF($6::text, ''), NULLIF($7::text, ''), $8, 'vi', 'full', NULLIF($9::text, '')::uuid, NULLIF($10::text, ''))
		RETURNING id::text`,
		tenantID, in.SKU, *in.Name, in.ShortDescription, in.Description, in.Brand, in.Category, *in.Status, actorID, in.BrandPronunciation).Scan(&id)
	if err != nil {
		if isUnique(err) {
			return nil, domain.ErrSKUTaken
		}
		return nil, brandPronunciationRefused(err)
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO product_variants (tenant_id, product_id, name, price_amount, currency, inventory_quantity)
		VALUES ($1, $2, 'Mặc định', $3, 'VND', $4)`, tenantID, id, *in.PriceVND, *in.Stock); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO product_inventory_snapshots (tenant_id, product_id, source, available_quantity, captured_at)
		VALUES ($1, $2, 'manual', $3, clock_timestamp())`, tenantID, id, *in.Stock); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.GetProduct(ctx, tenantID, id)
}

func (r *postgresProductRepo) UpdateProduct(ctx context.Context, tenantID, productID string, in domain.ProductInput) (*domain.Product, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err = lockProduct(ctx, tx, tenantID, productID); err != nil {
		return nil, err
	}
	if err = productInUse(ctx, tx, tenantID, productID); err != nil {
		return nil, err
	}
	if in.Brand != nil || in.BrandPronunciation != nil {
		// lockProduct holds the row lock, so this read sees the latest committed pair and nothing can change it
		// before the UPDATE below: the merged pair is validated against what will really be stored.
		var storedBrand, storedPron string
		if err = tx.QueryRow(ctx, `
			SELECT COALESCE(brand, ''), COALESCE(brand_pronunciation, '')
			FROM product_catalog_items WHERE tenant_id = $1 AND id = $2`,
			tenantID, productID).Scan(&storedBrand, &storedPron); err != nil {
			return nil, err
		}
		if err = domain.ResolveBrandPronunciation(storedBrand, storedPron, &in); err != nil {
			return nil, err
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE product_catalog_items SET
		  name = COALESCE($3::text, name),
		  sku = CASE WHEN $4::text IS NULL THEN sku ELSE NULLIF($4::text, '') END,
		  short_description = COALESCE($5::text, short_description),
		  description = COALESCE($6::text, description),
		  brand = CASE WHEN $7::text IS NULL THEN brand ELSE NULLIF($7::text, '') END,
		  category = CASE WHEN $8::text IS NULL THEN category ELSE NULLIF($8::text, '') END,
		  status = COALESCE($9::text, status),
		  brand_pronunciation = CASE WHEN $10::text IS NULL THEN brand_pronunciation ELSE NULLIF($10::text, '') END
		WHERE tenant_id = $1 AND id = $2`,
		tenantID, productID, in.Name, in.SKU, in.ShortDescription, in.Description, in.Brand, in.Category, in.Status, in.BrandPronunciation)
	if err != nil {
		if isUnique(err) {
			return nil, domain.ErrSKUTaken
		}
		return nil, brandPronunciationRefused(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrProductNotFound
	}
	if in.PriceVND != nil || in.Stock != nil {
		tag, err = tx.Exec(ctx, `
			UPDATE product_variants SET
			  price_amount = COALESCE($3::numeric, price_amount),
			  inventory_quantity = COALESCE($4::int, inventory_quantity)
			WHERE id = (SELECT id FROM product_variants WHERE tenant_id = $1 AND product_id = $2 ORDER BY created_at ASC LIMIT 1)
			  AND tenant_id = $1`, tenantID, productID, in.PriceVND, in.Stock)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 { // a product created outside this API has no variant yet
			if _, err = tx.Exec(ctx, `
				INSERT INTO product_variants (tenant_id, product_id, name, price_amount, currency, inventory_quantity)
				VALUES ($1, $2, 'Mặc định', COALESCE($3::numeric, 0), 'VND', COALESCE($4::int, 0))`,
				tenantID, productID, in.PriceVND, in.Stock); err != nil {
				return nil, err
			}
		}
	}
	if in.Stock != nil {
		if _, err = tx.Exec(ctx, `
			INSERT INTO product_inventory_snapshots (tenant_id, product_id, source, available_quantity, captured_at)
			VALUES ($1, $2, 'manual', $3, clock_timestamp())`, tenantID, productID, *in.Stock); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.GetProduct(ctx, tenantID, productID)
}

func (r *postgresProductRepo) ListProducts(ctx context.Context, tenantID string, includeArchived bool) ([]*domain.Product, error) {
	rows, err := r.db.Query(ctx, productSelect+`
		WHERE p.tenant_id = $1 AND ($2 OR p.status <> 'archived')
		ORDER BY p.created_at DESC LIMIT 500`, tenantID, includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	products := []*domain.Product{}
	for rows.Next() {
		p, err := scanProduct(rows, tenantID)
		if err != nil {
			return nil, err
		}
		products = append(products, p)
	}
	return products, rows.Err()
}

func (r *postgresProductRepo) GetProduct(ctx context.Context, tenantID, productID string) (*domain.Product, error) {
	p, err := scanProduct(r.db.QueryRow(ctx, productSelect+` WHERE p.tenant_id = $1 AND p.id = $2`, tenantID, productID), tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProductNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := r.db.Query(ctx, `
		SELECT id::text, product_id::text, claim_type, claim_text, status, created_at, updated_at
		FROM product_claims
		WHERE tenant_id = $1 AND product_id = $2 AND status <> 'archived'
		ORDER BY created_at ASC LIMIT 200`, tenantID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p.Claims = []domain.Claim{}
	for rows.Next() {
		var c domain.Claim
		if err := rows.Scan(&c.ID, &c.ProductID, &c.Type, &c.Text, &c.Status, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		p.Claims = append(p.Claims, c)
	}
	return p, rows.Err()
}

const claimReturning = ` RETURNING id::text, product_id::text, claim_type, claim_text, status, created_at, updated_at`

func (r *postgresProductRepo) CreateClaim(ctx context.Context, tenantID, productID, actorID, claimType, text string) (*domain.Claim, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err = lockProduct(ctx, tx, tenantID, productID); err != nil {
		return nil, err
	}
	if err = productInUse(ctx, tx, tenantID, productID); err != nil {
		return nil, err
	}
	var c domain.Claim
	err = tx.QueryRow(ctx, `
		INSERT INTO product_claims (tenant_id, product_id, claim_type, claim_text, status, locale, created_by)
		VALUES ($1, $2, $3, $4, 'draft', 'vi', NULLIF($5::text, '')::uuid)`+claimReturning,
		tenantID, productID, claimType, text, actorID).
		Scan(&c.ID, &c.ProductID, &c.Type, &c.Text, &c.Status, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *postgresProductRepo) UpdateClaim(ctx context.Context, tenantID, productID, claimID string, in domain.ClaimInput) (*domain.Claim, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err = lockProduct(ctx, tx, tenantID, productID); err != nil {
		if errors.Is(err, domain.ErrProductNotFound) {
			return nil, domain.ErrClaimNotFound
		}
		return nil, err
	}
	if err = productInUse(ctx, tx, tenantID, productID); err != nil {
		return nil, err
	}
	var c domain.Claim
	err = tx.QueryRow(ctx, `
		UPDATE product_claims SET
		  claim_type = COALESCE($4::text, claim_type),
		  status = CASE WHEN $5::text IS NOT NULL AND $5::text <> claim_text THEN 'draft' ELSE COALESCE($6::text, status) END,
		  claim_text = COALESCE($5::text, CASE WHEN $6::text = 'approved' AND $7::text IS NOT NULL THEN $8::text END, claim_text)
		WHERE tenant_id = $1 AND product_id = $2 AND id = $3
		  AND ($7::text IS NULL OR claim_text = $7::text)`+claimReturning,
		tenantID, productID, claimID, in.Type, in.Text, in.Status, in.ExpectedText, in.ApprovedText).
		Scan(&c.ID, &c.ProductID, &c.Type, &c.Text, &c.Status, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM product_claims WHERE tenant_id = $1 AND product_id = $2 AND id = $3)`, tenantID, productID, claimID).Scan(&exists)
		if exists {
			return nil, domain.ErrClaimStale
		}
		return nil, domain.ErrClaimNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &c, nil
}

// Once a session is ready or running, the facts it was prepared with must not change under it.
var lockedSessionStatuses = map[string]bool{
	"ready": true, "live": true, "paused": true, "ending": true, "ended": true, "canceled": true, "failed": true,
}

func (r *postgresProductRepo) GetSessionProducts(ctx context.Context, tenantID, sessionID string) (*domain.SessionProducts, error) {
	var status string
	err := r.db.QueryRow(ctx, `SELECT status FROM stream_sessions WHERE tenant_id = $1 AND id = $2`, tenantID, sessionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return r.sessionProducts(ctx, r.db, tenantID, sessionID, lockedSessionStatuses[status])
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (r *postgresProductRepo) sessionProducts(ctx context.Context, q querier, tenantID, sessionID string, locked bool) (*domain.SessionProducts, error) {
	rows, err := q.Query(ctx, `
		SELECT product_id::text FROM stream_session_products
		WHERE tenant_id = $1 AND session_id = $2
		ORDER BY display_order ASC, created_at ASC`, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &domain.SessionProducts{SessionID: sessionID, ProductIDs: []string{}, Locked: locked}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out.ProductIDs = append(out.ProductIDs, id)
	}
	return out, rows.Err()
}

func (r *postgresProductRepo) SetSessionProducts(ctx context.Context, tenantID, sessionID string, productIDs []string) (*domain.SessionProducts, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM stream_sessions WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, sessionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	if lockedSessionStatuses[status] {
		return nil, domain.ErrSessionLocked
	}
	var preparing bool
	if err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM ai_runtime_sessions rs
		               WHERE rs.tenant_id = $1 AND rs.stream_session_id = $2 AND `+runtimeFreezing+`)`,
		tenantID, sessionID).Scan(&preparing); err != nil {
		return nil, err
	}
	if preparing {
		return nil, domain.ErrSessionLocked
	}
	if len(productIDs) > 0 {
		rows, err := tx.Query(ctx, `
			SELECT id FROM product_catalog_items
			WHERE tenant_id = $1 AND id::text = ANY($2::text[]) AND status <> 'archived'
			ORDER BY id FOR SHARE`, tenantID, productIDs)
		if err != nil {
			return nil, err
		}
		found := 0
		for rows.Next() {
			found++
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if found != len(productIDs) {
			return nil, fmt.Errorf("%w: a product does not exist or is archived", domain.ErrProductInvalid)
		}
	}
	if _, err = tx.Exec(ctx, `
		DELETE FROM stream_session_products
		WHERE tenant_id = $1 AND session_id = $2 AND NOT (product_id::text = ANY($3::text[]))`, tenantID, sessionID, productIDs); err != nil {
		return nil, err
	}
	for index, id := range productIDs {
		if _, err = tx.Exec(ctx, `
			INSERT INTO stream_session_products (tenant_id, session_id, product_id, variant_id, display_order, is_featured)
			VALUES ($1, $2, $3::uuid,
			        (SELECT id FROM product_variants WHERE tenant_id = $1 AND product_id = $3::uuid ORDER BY created_at ASC LIMIT 1),
			        $4, $5)
			ON CONFLICT (tenant_id, session_id, product_id)
			DO UPDATE SET display_order = EXCLUDED.display_order, is_featured = EXCLUDED.is_featured, variant_id = EXCLUDED.variant_id`,
			tenantID, sessionID, id, index, index == 0); err != nil {
			return nil, err
		}
	}
	result, err := r.sessionProducts(ctx, tx, tenantID, sessionID, false)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}
