package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// SQL identifiers/fields come exclusively from this source allowlist. In particular
// session metadata, provider credentials, destination refs and other users are absent.
var exportSources = map[string]struct{ table, fields string }{
	"products": {"product_catalog_items", `'id',p.id,'name',p.name,'sku',p.sku,'description',p.description,'short_description',p.short_description,'brand',p.brand,'brand_pronunciation',p.brand_pronunciation,'category',p.category,'status',p.status,'created_at',p.created_at,'updated_at',p.updated_at`},
	"variants": {"product_variants", `'id',p.id,'product_id',p.product_id,'name',p.name,'price_amount',p.price_amount,'currency',p.currency,'inventory_quantity',p.inventory_quantity`},
	"claims":   {"product_claims", `'id',p.id,'product_id',p.product_id,'claim_type',p.claim_type,'claim_text',p.claim_text,'status',p.status,'created_at',p.created_at`},
	"scripts":  {"scripts", `'id',p.id,'title',p.title,'language',p.language,'content',p.content,'status',p.status,'created_at',p.created_at,'updated_at',p.updated_at`},
	"sessions": {"stream_sessions", `'id',p.id,'title',p.title,'platform',p.platform,'status',p.status,'scheduled_start_at',p.scheduled_start_at,'actual_start_at',p.actual_start_at,'actual_end_at',p.actual_end_at,'created_at',p.created_at,'updated_at',p.updated_at`},
}

func (r *PostgresRepository) ExportWorkspace(ctx context.Context, tenantID, userID, resource, after string) (domain.ExportPage, error) {
	page := domain.ExportPage{Resource: resource, Records: []json.RawMessage{}}
	src, ok := exportSources[resource]
	if !ok {
		return page, domain.ErrInvalidInput
	}
	var allowed bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_members WHERE tenant_id=$1 AND user_id=$2 AND role='owner')`, tenantID, userID).Scan(&allowed); err != nil {
		return page, err
	}
	if !allowed {
		return page, domain.ErrForbidden
	}
	var cursor any
	if after != "" {
		cursor = after
	}
	sql := fmt.Sprintf(`SELECT p.id::text,jsonb_build_object(%s) FROM %s p WHERE p.tenant_id=$1
 AND EXISTS(SELECT 1 FROM tenant_members m WHERE m.tenant_id=p.tenant_id AND m.user_id=$2 AND m.role='owner')
 AND ($3::uuid IS NULL OR p.id>$3::uuid) ORDER BY p.id LIMIT 101`, src.fields, src.table)
	rows, err := r.db.Query(ctx, sql, tenantID, userID, cursor)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var last string
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return page, err
		}
		if len(page.Records) == 100 {
			page.NextCursor = last
			break
		}
		page.Records = append(page.Records, json.RawMessage(raw))
		last = id
	}
	return page, rows.Err()
}
