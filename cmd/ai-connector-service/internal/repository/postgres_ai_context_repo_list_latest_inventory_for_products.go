package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresAIContextRepo) listLatestInventoryForProducts(ctx context.Context, tenantID string, productIDs []string) (map[string]domain.AIInventoryContext, error) {
	query := `
		SELECT DISTINCT ON (pis.product_id)
			pis.product_id::text,
			pis.available_quantity,
			pis.reserved_quantity,
			pis.low_stock_threshold,
			pis.captured_at
		FROM product_inventory_snapshots pis
		WHERE pis.tenant_id = $1
			AND pis.product_id::text = ANY($2::text[])
		ORDER BY pis.product_id, (pis.variant_id IS NOT NULL), pis.captured_at DESC`

	rows, err := r.db.Query(ctx, query, tenantID, productIDs)
	if err != nil {
		return nil, fmt.Errorf("list AI context inventory snapshots: %w", err)
	}
	defer rows.Close()

	out := map[string]domain.AIInventoryContext{}
	for rows.Next() {
		var (
			productID         string
			available         int
			reserved          int
			lowStockThreshold *int
			capturedAt        time.Time
		)
		if err := rows.Scan(&productID, &available, &reserved, &lowStockThreshold, &capturedAt); err != nil {
			return nil, fmt.Errorf("scan AI context inventory snapshot: %w", err)
		}
		out[productID] = domain.AIInventoryContext{
			AvailableQuantity: &available,
			ReservedQuantity:  &reserved,
			LowStockThreshold: lowStockThreshold,
			CapturedAt:        &capturedAt,
			Source:            "inventory_snapshot",
		}
	}
	return out, rows.Err()
}

func (r *postgresAIContextRepo) GetViewerForAIContext(ctx context.Context, query domain.AIViewerContextQuery) (*domain.AIViewerContext, error) {
	platform := strings.ToLower(strings.TrimSpace(query.Platform))
	platformUserID := strings.TrimSpace(query.PlatformUserID)
	if query.TenantID == "" || platform == "" || platformUserID == "" {
		return nil, nil
	}

	row := r.db.QueryRow(ctx, `
		SELECT
			id::text,
			platform,
			platform_user_id,
			COALESCE(username, ''),
			COALESCE(display_name, ''),
			COALESCE(locale, ''),
			COALESCE(timezone, ''),
			engagement_score::text,
			COALESCE(loyalty_tier, ''),
			is_vip,
			is_moderator,
			ai_consent_status,
			pii_classification,
			last_seen_at
		FROM viewer_profiles
		WHERE tenant_id = $1
			AND platform = $2
			AND platform_user_id = $3`,
		query.TenantID,
		platform,
		platformUserID,
	)

	viewer := &domain.AIViewerContext{}
	if err := row.Scan(
		&viewer.ID,
		&viewer.Platform,
		&viewer.PlatformUserID,
		&viewer.Username,
		&viewer.DisplayName,
		&viewer.Locale,
		&viewer.Timezone,
		&viewer.EngagementScore,
		&viewer.LoyaltyTier,
		&viewer.IsVIP,
		&viewer.IsModerator,
		&viewer.AIConsentStatus,
		&viewer.PIIClassification,
		&viewer.LastSeenAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get AI context viewer: %w", err)
	}

	signals, err := r.listViewerSignals(ctx, query.TenantID, viewer.ID, clampLimit(query.LimitSignals, 5, 20))
	if err != nil {
		return nil, err
	}
	viewer.RecentSignals = signals
	return viewer, nil
}

func (r *postgresAIContextRepo) listViewerSignals(ctx context.Context, tenantID, viewerID string, limit int) ([]domain.AIViewerProductSignalContext, error) {
	rows, err := r.db.Query(ctx, `
		SELECT
			vps.signal_type,
			vps.signal_strength,
			COALESCE(p.id::text, ''),
			COALESCE(p.sku, ''),
			COALESCE(p.name, ''),
			vps.occurred_at
		FROM viewer_product_signals vps
		LEFT JOIN product_catalog_items p
			ON p.id = vps.product_id
			AND p.tenant_id = vps.tenant_id
		WHERE vps.tenant_id = $1
			AND vps.viewer_id = $2
		ORDER BY vps.occurred_at DESC
		LIMIT $3`,
		tenantID,
		viewerID,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list AI context viewer signals: %w", err)
	}
	defer rows.Close()

	signals := []domain.AIViewerProductSignalContext{}
	for rows.Next() {
		signal := domain.AIViewerProductSignalContext{}
		if err := rows.Scan(
			&signal.SignalType,
			&signal.SignalStrength,
			&signal.ProductID,
			&signal.ProductSKU,
			&signal.ProductName,
			&signal.OccurredAt,
		); err != nil {
			return nil, fmt.Errorf("scan AI context viewer signal: %w", err)
		}
		signals = append(signals, signal)
	}
	return signals, rows.Err()
}

func (r *postgresAIContextRepo) CreateAIContextSnapshot(ctx context.Context, snapshot *domain.AIContextSnapshot) error {
	if snapshot == nil {
		return fmt.Errorf("AI context snapshot is required")
	}
	if snapshot.ContextPayload == nil {
		return fmt.Errorf("AI context snapshot payload is required")
	}

	if snapshot.ContextVersion <= 0 {
		snapshot.ContextVersion = domain.AIContextVersion
	}
	if snapshot.Status == "" {
		snapshot.Status = "created"
	}
	if snapshot.CreatedAt.IsZero() {
		snapshot.CreatedAt = time.Now().UTC()
	}
	if snapshot.ContextHash == "" {
		hash, err := domain.HashAIContext(snapshot.ContextPayload)
		if err != nil {
			return fmt.Errorf("hash AI context snapshot: %w", err)
		}
		snapshot.ContextHash = hash
	}
	payloadJSON, err := json.Marshal(snapshot.ContextPayload)
	if err != nil {
		return fmt.Errorf("marshal AI context snapshot payload: %w", err)
	}

	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin AI context snapshot transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row := tx.QueryRow(ctx, `
		INSERT INTO ai_context_snapshots (
			id,
			tenant_id,
			session_id,
			request_id,
			idempotency_key,
			source_event_id,
			viewer_profile_id,
			context_version,
			status,
			context_payload,
			context_hash,
			expires_at,
			created_at
		) VALUES (
			COALESCE(NULLIF($1, '')::uuid, gen_random_uuid()),
			$2,
			$3,
			$4,
			$5,
			$6,
			$7,
			$8,
			$9,
			$10,
			$11,
			$12,
			$13
		)
		ON CONFLICT (tenant_id, request_id) DO UPDATE
		SET idempotency_key = EXCLUDED.idempotency_key,
			source_event_id = EXCLUDED.source_event_id,
			viewer_profile_id = EXCLUDED.viewer_profile_id,
			context_version = EXCLUDED.context_version,
			status = EXCLUDED.status,
			context_payload = EXCLUDED.context_payload,
			context_hash = EXCLUDED.context_hash,
			expires_at = EXCLUDED.expires_at
		RETURNING id::text`,
		snapshot.ID,
		snapshot.TenantID,
		nullableUUIDString(snapshot.SessionID),
		snapshot.RequestID,
		snapshot.IdempotencyKey,
		nullableString(snapshot.SourceEventID),
		nullableUUIDString(snapshot.ViewerProfileID),
		snapshot.ContextVersion,
		snapshot.Status,
		payloadJSON,
		snapshot.ContextHash,
		snapshot.ExpiresAt,
		snapshot.CreatedAt,
	)
	if err := row.Scan(&snapshot.ID); err != nil {
		return fmt.Errorf("insert AI context snapshot: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM ai_context_snapshot_products WHERE tenant_id = $1 AND snapshot_id = $2`, snapshot.TenantID, snapshot.ID); err != nil {
		return fmt.Errorf("clear AI context snapshot product links: %w", err)
	}
	for _, link := range snapshot.ProductLinks {
		if !validUUID(link.ProductID) {
			continue
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO ai_context_snapshot_products (
				snapshot_id,
				tenant_id,
				product_id,
				variant_id,
				position
			) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (snapshot_id, product_id) DO UPDATE
			SET variant_id = EXCLUDED.variant_id,
				position = EXCLUDED.position`,
			snapshot.ID,
			snapshot.TenantID,
			link.ProductID,
			nullableUUIDString(link.VariantID),
			link.Position,
		)
		if err != nil {
			return fmt.Errorf("insert AI context snapshot product link: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit AI context snapshot transaction: %w", err)
	}
	return nil
}

type productLiveOverride struct {
	variantID           string
	livePriceAmount     string
	liveCurrency        string
	livePromotionText   string
	promotionValidUntil *time.Time
}

func (o productLiveOverride) hasValues() bool {
	return o.variantID != "" ||
		o.livePriceAmount != "" ||
		o.liveCurrency != "" ||
		o.livePromotionText != "" ||
		o.promotionValidUntil != nil
}
