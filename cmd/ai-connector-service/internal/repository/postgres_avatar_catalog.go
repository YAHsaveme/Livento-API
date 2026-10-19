package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const avatarCatalogColumns = `
	id, slug, display_name, gender, language, thumbnail_url, kind, provider_ref,
	voice_id, tts_tempo, sample_line, tier, status, sort_order, min_plan_code`

func (r *postgresAIRuntimeControlRepository) GetAvatarCatalogForHostConfig(ctx context.Context, tenantID, aiHostConfigID string) (*domain.AvatarCatalog, error) {
	row := r.db.QueryRow(ctx, `
		SELECT `+avatarCatalogColumns+`
		FROM ai_host_configs config
		JOIN avatar_catalog catalog ON catalog.id = config.avatar_catalog_id
		WHERE config.tenant_id = $1
		  AND config.id = $2`, tenantID, aiHostConfigID)
	catalog, err := scanAvatarCatalog(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get avatar catalog for AI host config: %w", err)
	}
	return catalog, nil
}

func (r *postgresAIRuntimeControlRepository) ListEligibleActiveAvatarCatalog(ctx context.Context, tenantID string) ([]*domain.AvatarCatalog, error) {
	rows, err := r.db.Query(ctx, `
		SELECT `+avatarCatalogColumns+`
		FROM avatar_catalog catalog
		WHERE catalog.status = 'active'
		  AND (
			catalog.min_plan_code IS NULL
			OR EXISTS (
				SELECT 1
				FROM customer_subscriptions subscription
				JOIN service_plans plan ON plan.id = subscription.plan_id
				WHERE subscription.tenant_id = $1
				  AND subscription.status = 'active'
				  AND (subscription.current_period_end IS NULL OR subscription.current_period_end > CURRENT_TIMESTAMP)
				  AND plan.code = catalog.min_plan_code
			)
		  )
		ORDER BY catalog.sort_order ASC, catalog.display_name ASC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list eligible avatar catalog: %w", err)
	}
	defer rows.Close()
	catalog := make([]*domain.AvatarCatalog, 0)
	for rows.Next() {
		row, err := scanAvatarCatalog(rows)
		if err != nil {
			return nil, fmt.Errorf("scan avatar catalog: %w", err)
		}
		catalog = append(catalog, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list eligible avatar catalog: %w", err)
	}
	return catalog, nil
}

func scanAvatarCatalog(row rowScanner) (*domain.AvatarCatalog, error) {
	var catalog domain.AvatarCatalog
	var thumbnailURL, minPlanCode *string
	if err := row.Scan(
		&catalog.ID,
		&catalog.Slug,
		&catalog.DisplayName,
		&catalog.Gender,
		&catalog.Language,
		&thumbnailURL,
		&catalog.Kind,
		&catalog.ProviderRef,
		&catalog.VoiceID,
		&catalog.TTSTempo,
		&catalog.SampleLine,
		&catalog.Tier,
		&catalog.Status,
		&catalog.SortOrder,
		&minPlanCode,
	); err != nil {
		return nil, err
	}
	catalog.ThumbnailURL = stringValue(thumbnailURL)
	catalog.MinPlanCode = stringValue(minPlanCode)
	return &catalog, nil
}
