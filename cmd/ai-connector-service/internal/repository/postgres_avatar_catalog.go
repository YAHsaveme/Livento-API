package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const avatarCatalogColumns = `
	catalog.id, catalog.slug, catalog.display_name, catalog.gender, catalog.language, catalog.thumbnail_url, catalog.kind,
	catalog.provider_ref, catalog.suggested_voice_id, catalog.sample_line, catalog.tier, catalog.status, catalog.sort_order,
	catalog.min_plan_code, catalog.owner_tenant_id, catalog.provider, catalog.connection_id::text, catalog.avatar_params`

func (r *postgresAIRuntimeControlRepository) GetAvatarCatalogForHostConfig(ctx context.Context, tenantID, aiHostConfigID, castAvatarCatalogID string) (*domain.AvatarCatalog, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+avatarCatalogColumns+`, COALESCE(config.media_profile->>'voice_id', '')
		FROM ai_host_configs config
		JOIN avatar_catalog catalog ON catalog.id = COALESCE(NULLIF($3, '')::uuid, config.avatar_catalog_id)
		WHERE config.tenant_id = $1
		  AND config.id = $2
		  AND (catalog.owner_tenant_id IS NULL OR catalog.owner_tenant_id = config.tenant_id)`, tenantID, aiHostConfigID, castAvatarCatalogID)
	var hostVoice string
	catalog, err := scanAvatarCatalog(row, &hostVoice)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get avatar catalog for AI host config: %w", err)
	}
	catalog.HostVoiceID = hostVoice
	catalog.Eligible = true // a configuration that already references the row is not re-checked at start
	return catalog, nil
}

// ListVisibleAvatarCatalog: eligibility is a minimum-plan rule over service_plans.eligibility_rank (migration 000100; NULL
// falls back to sort_order, as for every legacy plan): the tenant needs an active subscription whose plan ranks at or after
// the plan named by min_plan_code. The rank is separate from sort_order so catalogue display order never changes who qualifies.
func (r *postgresAIRuntimeControlRepository) ListVisibleAvatarCatalog(ctx context.Context, tenantID string) ([]*domain.AvatarCatalog, error) {
	rows, err := r.db.Query(ctx, `
		SELECT `+avatarCatalogColumns+`,
		  (catalog.min_plan_code IS NULL OR EXISTS (
			SELECT 1
			FROM customer_subscriptions subscription
			JOIN service_plans owned ON owned.id = subscription.plan_id
			JOIN service_plans minimum ON minimum.code = catalog.min_plan_code
			WHERE subscription.tenant_id = $1
			  AND subscription.status = 'active'
			  AND (subscription.current_period_end IS NULL OR subscription.current_period_end > CURRENT_TIMESTAMP)
			  AND COALESCE(owned.eligibility_rank, owned.sort_order) >= COALESCE(minimum.eligibility_rank, minimum.sort_order)
		  )) AS eligible
		FROM avatar_catalog catalog
		WHERE catalog.status = 'active'
		  AND (catalog.owner_tenant_id IS NULL OR catalog.owner_tenant_id = $1)
		ORDER BY catalog.sort_order ASC, catalog.display_name ASC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list visible avatar catalog: %w", err)
	}
	defer rows.Close()
	catalog := make([]*domain.AvatarCatalog, 0)
	for rows.Next() {
		var eligible bool
		row, err := scanAvatarCatalog(rows, &eligible)
		if err != nil {
			return nil, fmt.Errorf("scan avatar catalog: %w", err)
		}
		row.Eligible = eligible
		catalog = append(catalog, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list visible avatar catalog: %w", err)
	}
	return catalog, nil
}

// scanAvatarCatalog scans the catalog columns plus one trailing value (the host voice, or the eligibility flag).
func scanAvatarCatalog(row rowScanner, trailing any) (*domain.AvatarCatalog, error) {
	var catalog domain.AvatarCatalog
	var thumbnailURL, suggestedVoice, minPlanCode, ownerTenant, connectionID *string
	var params []byte
	if err := row.Scan(
		&catalog.ID,
		&catalog.Slug,
		&catalog.DisplayName,
		&catalog.Gender,
		&catalog.Language,
		&thumbnailURL,
		&catalog.Kind,
		&catalog.ProviderRef,
		&suggestedVoice,
		&catalog.SampleLine,
		&catalog.Tier,
		&catalog.Status,
		&catalog.SortOrder,
		&minPlanCode,
		&ownerTenant,
		&catalog.Provider,
		&connectionID,
		&params,
		trailing,
	); err != nil {
		return nil, err
	}
	var err error
	if catalog.AvatarParams, err = decodeAvatarParams(params); err != nil {
		return nil, err
	}
	catalog.ThumbnailURL = stringValue(thumbnailURL)
	catalog.SuggestedVoiceID = stringValue(suggestedVoice)
	catalog.MinPlanCode = stringValue(minPlanCode)
	catalog.OwnerTenantID = stringValue(ownerTenant)
	catalog.ConnectionID = stringValue(connectionID)
	return &catalog, nil
}
