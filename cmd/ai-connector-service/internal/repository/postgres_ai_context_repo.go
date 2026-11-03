package repository

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	defaultAIContextProductLimit       = 5
	maxAIContextProductLimit           = 20
	defaultAIContextClaimsPerProduct   = 6
	maxAIContextClaimsPerProduct       = 60
	defaultAIContextVariantsPerProduct = 4
	maxAIContextVariantsPerProduct     = 10
)

type postgresAIContextRepo struct {
	db *pgxpool.Pool
}

func NewPostgresAIContextRepository(db *pgxpool.Pool) domain.AIContextRepository {
	return &postgresAIContextRepo{db: db}
}

func (r *postgresAIContextRepo) ListProductsForAIContext(ctx context.Context, query domain.AIProductContextQuery) ([]domain.AIProductContext, error) {
	limit := clampLimit(query.Limit, defaultAIContextProductLimit, maxAIContextProductLimit)
	claimsLimit := clampLimit(query.ClaimsPerProduct, defaultAIContextClaimsPerProduct, maxAIContextClaimsPerProduct)
	variantsLimit := clampLimit(query.VariantsPerProduct, defaultAIContextVariantsPerProduct, maxAIContextVariantsPerProduct)

	refs := normalizeRefs(query.ProductRefs)
	var (
		products  []domain.AIProductContext
		overrides map[string]productLiveOverride
		err       error
	)

	if len(refs) > 0 {
		products, overrides, err = r.listProductsByRefs(ctx, query.TenantID, refs, limit)
	} else if validUUID(query.SessionID) {
		products, overrides, err = r.listProductsBySession(ctx, query.TenantID, query.SessionID, limit)
	} else {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(products) == 0 {
		return products, nil
	}

	productIDs := make([]string, 0, len(products))
	for _, product := range products {
		productIDs = append(productIDs, product.ID)
	}

	variants, err := r.listVariantsForProducts(ctx, query.TenantID, productIDs, variantsLimit)
	if err != nil {
		return nil, err
	}
	claims, err := r.listClaimsForProducts(ctx, query.TenantID, productIDs, claimsLimit, query.ClaimsInCreationOrder)
	if err != nil {
		return nil, err
	}
	inventory, err := r.listLatestInventoryForProducts(ctx, query.TenantID, productIDs)
	if err != nil {
		return nil, err
	}

	for idx := range products {
		productID := products[idx].ID
		products[idx].Variants = variants[productID]
		products[idx].Claims = claims[productID]

		if latest, ok := inventory[productID]; ok {
			products[idx].CurrentInventory = &latest
		}
		if override, ok := overrides[productID]; ok {
			applyLiveOverride(&products[idx], override)
		}
		if products[idx].CurrentPrice == nil || products[idx].CurrentInventory == nil {
			applyPrimaryVariantFacts(&products[idx])
		}
	}

	return products, nil
}

func (r *postgresAIContextRepo) listProductsByRefs(ctx context.Context, tenantID string, refs []string, limit int) ([]domain.AIProductContext, map[string]productLiveOverride, error) {
	query := `
		SELECT
			p.id::text,
			COALESCE(p.external_product_id, ''),
			COALESCE(p.sku, ''),
			COALESCE(p.slug, ''),
			p.name,
			p.short_description,
			COALESCE(p.brand, ''),
			COALESCE(p.brand_pronunciation, ''),
			COALESCE(p.category, ''),
			p.tags,
			p.status,
			p.language,
			COALESCE(p.primary_image_url, ''),
			COALESCE(p.landing_url, ''),
			p.ai_summary,
			p.ai_sales_notes,
			p.policy_notes,
			NULL::text AS variant_id,
			NULL::text AS live_price_amount,
			NULL::text AS live_currency,
			NULL::text AS live_promotion_text,
			NULL::timestamptz AS promotion_valid_until
		FROM product_catalog_items p
		WHERE p.tenant_id = $1
			AND p.ai_visibility <> 'hidden'
			AND p.status IN ('active', 'out_of_stock')
			AND (
				p.id::text = ANY($2::text[])
				OR p.external_product_id = ANY($2::text[])
				OR p.sku = ANY($2::text[])
				OR p.slug = ANY($2::text[])
			)
		ORDER BY p.updated_at DESC
		LIMIT $3`

	return r.scanProducts(ctx, query, tenantID, refs, limit)
}

func (r *postgresAIContextRepo) listProductsBySession(ctx context.Context, tenantID, sessionID string, limit int) ([]domain.AIProductContext, map[string]productLiveOverride, error) {
	query := `
		SELECT
			p.id::text,
			COALESCE(p.external_product_id, ''),
			COALESCE(p.sku, ''),
			COALESCE(p.slug, ''),
			p.name,
			p.short_description,
			COALESCE(p.brand, ''),
			COALESCE(p.brand_pronunciation, ''),
			COALESCE(p.category, ''),
			p.tags,
			p.status,
			p.language,
			COALESCE(p.primary_image_url, ''),
			COALESCE(p.landing_url, ''),
			p.ai_summary,
			p.ai_sales_notes,
			p.policy_notes,
			sp.variant_id::text,
			sp.live_price_amount::text,
			sp.live_currency,
			sp.live_promotion_text,
			sp.promotion_valid_until
		FROM stream_session_products sp
		JOIN product_catalog_items p
			ON p.id = sp.product_id
			AND p.tenant_id = sp.tenant_id
		WHERE sp.tenant_id = $1
			AND sp.session_id = $2
			AND p.ai_visibility <> 'hidden'
			AND p.status IN ('active', 'out_of_stock')
		ORDER BY sp.display_order ASC, sp.created_at ASC
		LIMIT $3`

	return r.scanProducts(ctx, query, tenantID, sessionID, limit)
}

func (r *postgresAIContextRepo) scanProducts(ctx context.Context, query string, args ...any) ([]domain.AIProductContext, map[string]productLiveOverride, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list AI context products: %w", err)
	}
	defer rows.Close()

	products := []domain.AIProductContext{}
	overrides := map[string]productLiveOverride{}
	for rows.Next() {
		product, override, err := scanAIProductContext(rows)
		if err != nil {
			return nil, nil, fmt.Errorf("scan AI context product: %w", err)
		}
		products = append(products, product)
		if override.hasValues() {
			overrides[product.ID] = override
		}
	}
	return products, overrides, rows.Err()
}

func (r *postgresAIContextRepo) listVariantsForProducts(ctx context.Context, tenantID string, productIDs []string, limitPerProduct int) (map[string][]domain.AIProductVariantContext, error) {
	query := `
		WITH ranked AS (
			SELECT
				pv.product_id::text AS product_id,
				pv.id::text AS id,
				COALESCE(pv.external_variant_id, '') AS external_variant_id,
				COALESCE(pv.sku, '') AS sku,
				COALESCE(pv.name, '') AS name,
				pv.option_values,
				pv.status,
				pv.price_amount::text AS price_amount,
				pv.compare_at_amount::text AS compare_at_amount,
				pv.currency,
				pv.inventory_quantity,
				pv.inventory_policy,
				ROW_NUMBER() OVER (
					PARTITION BY pv.product_id
					ORDER BY CASE WHEN pv.status = 'active' THEN 0 ELSE 1 END, pv.updated_at DESC
				) AS rn
			FROM product_variants pv
			WHERE pv.tenant_id = $1
				AND pv.product_id::text = ANY($2::text[])
				AND pv.status IN ('active', 'out_of_stock')
		)
		SELECT
			product_id, id, external_variant_id, sku, name, option_values,
			status, price_amount, compare_at_amount, currency,
			inventory_quantity, inventory_policy
		FROM ranked
		WHERE rn <= $3
		ORDER BY product_id, rn`

	rows, err := r.db.Query(ctx, query, tenantID, productIDs, limitPerProduct)
	if err != nil {
		return nil, fmt.Errorf("list AI context product variants: %w", err)
	}
	defer rows.Close()

	out := map[string][]domain.AIProductVariantContext{}
	for rows.Next() {
		productID, variant, err := scanAIProductVariantContext(rows)
		if err != nil {
			return nil, fmt.Errorf("scan AI context product variant: %w", err)
		}
		out[productID] = append(out[productID], variant)
	}
	return out, rows.Err()
}

func (r *postgresAIContextRepo) listClaimsForProducts(ctx context.Context, tenantID string, productIDs []string, limitPerProduct int, creationOrder bool) (map[string][]domain.AIProductClaimContext, error) {
	query := `
		WITH ranked AS (
			SELECT
				pc.product_id::text AS product_id,
				pc.id::text AS id,
				pc.claim_type,
				pc.claim_text,
				pc.locale,
				COALESCE(pc.source_url, '') AS source_url,
				ROW_NUMBER() OVER (
					PARTITION BY pc.product_id
					ORDER BY ` + claimRankOrder(creationOrder) + `
				) AS rn
			FROM product_claims pc
			WHERE pc.tenant_id = $1
				AND pc.product_id::text = ANY($2::text[])
				AND pc.status = 'approved'
				AND (pc.valid_from IS NULL OR pc.valid_from <= CURRENT_TIMESTAMP)
				AND (pc.valid_until IS NULL OR pc.valid_until > CURRENT_TIMESTAMP)
		)
		SELECT product_id, id, claim_type, claim_text, locale, source_url
		FROM ranked
		WHERE rn <= $3
		ORDER BY product_id, rn`

	rows, err := r.db.Query(ctx, query, tenantID, productIDs, limitPerProduct)
	if err != nil {
		return nil, fmt.Errorf("list AI context product claims: %w", err)
	}
	defer rows.Close()

	out := map[string][]domain.AIProductClaimContext{}
	for rows.Next() {
		var productID string
		claim := domain.AIProductClaimContext{}
		if err := rows.Scan(&productID, &claim.ID, &claim.ClaimType, &claim.Text, &claim.Locale, &claim.SourceURL); err != nil {
			return nil, fmt.Errorf("scan AI context product claim: %w", err)
		}
		out[productID] = append(out[productID], claim)
	}
	return out, rows.Err()
}

// claimRankOrder is the per-product ranking used both to pick the top N claims
// and to return them. Default: most recently updated first (legacy behaviour).
// creationOrder: oldest first, stable when a claim is edited (merchant script facts).
func claimRankOrder(creationOrder bool) string {
	if creationOrder {
		return "pc.created_at ASC, pc.id ASC"
	}
	return "pc.updated_at DESC, pc.id ASC"
}
