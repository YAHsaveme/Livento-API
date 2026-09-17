package repository

import (
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
)

func (r *postgresPlatformRepo) ClaimWebhookEvent(
	ctx context.Context,
	event domain.WebhookEventRecord,
	now,
	leaseUntil time.Time,
) (*domain.WebhookEventClaim, error) {
	payloadJSON, err := marshalJSON(event.Payload)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	leaseUntil = leaseUntil.UTC()
	if !leaseUntil.After(now) {
		return nil, errors.New("webhook processing lease must end after claim time")
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO platform_webhook_events (
			platform, dedupe_key, event_type, user_open_id, payload,
			tenant_id, platform_connection_id, provider_subscription_id,
			received_at, processing_status, processing_attempts,
			next_attempt_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 0, $9, $9)
		ON CONFLICT (platform, dedupe_key) DO UPDATE SET
			tenant_id = COALESCE(platform_webhook_events.tenant_id, EXCLUDED.tenant_id),
			platform_connection_id = CASE
				WHEN platform_webhook_events.tenant_id IS NULL
				THEN EXCLUDED.platform_connection_id
				ELSE platform_webhook_events.platform_connection_id
			END,
			provider_subscription_id = COALESCE(
				platform_webhook_events.provider_subscription_id,
				EXCLUDED.provider_subscription_id
			)`,
		event.Platform,
		event.DedupeKey,
		event.EventType,
		nullableString(event.UserOpenID),
		payloadJSON,
		nullableString(event.TenantID),
		nullableString(event.PlatformConnectionID),
		nullableString(event.ProviderSubscriptionID),
		now,
		domain.WebhookProcessingPending,
	)
	if err != nil {
		return nil, err
	}

	var (
		eventID   string
		status    string
		leaseEnds sql.NullTime
	)
	err = tx.QueryRow(ctx, `
		SELECT id, processing_status, processing_lease_until
		FROM platform_webhook_events
		WHERE platform = $1 AND dedupe_key = $2
		FOR UPDATE`, event.Platform, event.DedupeKey).Scan(&eventID, &status, &leaseEnds)
	if err != nil {
		return nil, err
	}
	if status == domain.WebhookProcessingProcessed {
		return nil, domain.ErrWebhookDuplicate
	}
	if status == domain.WebhookProcessingInProgress && leaseEnds.Valid && leaseEnds.Time.After(now) {
		return nil, domain.ErrWebhookProcessing
	}

	claimToken := uuid.NewString()
	var attempt int
	err = tx.QueryRow(ctx, `
		UPDATE platform_webhook_events
		SET processing_status = $2,
			processing_attempts = processing_attempts + 1,
			processing_claim_token = $3,
			processing_lease_until = $4,
			last_processing_error = NULL,
			processed_at = NULL,
			updated_at = $5
		WHERE id = $1
		RETURNING processing_attempts`,
		eventID,
		domain.WebhookProcessingInProgress,
		claimToken,
		leaseUntil,
		now,
	).Scan(&attempt)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &domain.WebhookEventClaim{EventID: eventID, ClaimToken: claimToken, Attempt: attempt}, nil
}

func (r *postgresPlatformRepo) MarkWebhookEventProcessed(
	ctx context.Context,
	eventID,
	claimToken string,
	processedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_webhook_events
		SET processing_status = $3,
			processing_claim_token = NULL,
			processing_lease_until = NULL,
			next_attempt_at = $4,
			last_processing_error = NULL,
			processed_at = $4,
			updated_at = $4
		WHERE id = $1 AND processing_claim_token = $2 AND processing_status = $5`,
		eventID,
		claimToken,
		domain.WebhookProcessingProcessed,
		processedAt.UTC(),
		domain.WebhookProcessingInProgress,
	)
	return webhookClaimResult(tag.RowsAffected(), err)
}

func (r *postgresPlatformRepo) MarkWebhookEventFailed(
	ctx context.Context,
	eventID,
	claimToken,
	reason string,
	failedAt time.Time,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_webhook_events
		SET processing_status = $3,
			processing_claim_token = NULL,
			processing_lease_until = NULL,
			next_attempt_at = $4::timestamptz + make_interval(secs => LEAST(3600, 5 * power(2, LEAST(processing_attempts - 1, 10)))::double precision),
			last_processing_error = $5,
			processed_at = NULL,
			updated_at = $4
		WHERE id = $1 AND processing_claim_token = $2 AND processing_status = $6`,
		eventID,
		claimToken,
		domain.WebhookProcessingFailed,
		failedAt.UTC(),
		safeWebhookProcessingError(reason),
		domain.WebhookProcessingInProgress,
	)
	return webhookClaimResult(tag.RowsAffected(), err)
}

func webhookClaimResult(rows int64, err error) error {
	if err != nil {
		return err
	}
	if rows == 0 {
		return domain.ErrWebhookProcessingClaimLost
	}
	return nil
}

func safeWebhookProcessingError(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "webhook processing failed"
	}
	if len(value) > 1000 {
		return value[:1000]
	}
	return value
}

func (r *postgresPlatformRepo) CreateTradeOrder(ctx context.Context, order *domain.TradeOrder) error {
	metadataJSON, err := marshalJSON(order.Metadata)
	if err != nil {
		return err
	}

	query := `
		INSERT INTO platform_trade_orders (
			id, tenant_id, platform, connection_id, internal_order_id,
			trade_order_id, status, is_sandbox, metadata, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`

	now := time.Now().UTC()
	if order.ID == "" {
		order.ID = uuid.New().String()
	}
	if order.CreatedAt.IsZero() {
		order.CreatedAt = now
	}
	order.UpdatedAt = now

	_, err = r.db.Exec(ctx, query,
		order.ID,
		nullableString(order.TenantID),
		order.Platform,
		nullableString(order.ConnectionID),
		order.InternalOrderID,
		nullableString(order.TradeOrderID),
		order.Status,
		order.IsSandbox,
		metadataJSON,
		order.CreatedAt,
		order.UpdatedAt,
	)
	return err
}

func (r *postgresPlatformRepo) GetTradeOrderByInternalID(ctx context.Context, platform, internalOrderID string) (*domain.TradeOrder, error) {
	query := `
		SELECT id, tenant_id, platform, connection_id, internal_order_id, trade_order_id,
			status, is_sandbox, metadata, fulfilled_at, created_at, updated_at
		FROM platform_trade_orders
		WHERE platform = $1 AND internal_order_id = $2`

	order, err := scanTradeOrder(r.db.QueryRow(ctx, query, platform, internalOrderID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrOrderNotFound
		}
		return nil, err
	}
	return order, nil
}

func (r *postgresPlatformRepo) GetTradeOrderByTradeOrderID(ctx context.Context, platform, tradeOrderID string) (*domain.TradeOrder, error) {
	query := `
		SELECT id, tenant_id, platform, connection_id, internal_order_id, trade_order_id,
			status, is_sandbox, metadata, fulfilled_at, created_at, updated_at
		FROM platform_trade_orders
		WHERE platform = $1 AND trade_order_id = $2`

	order, err := scanTradeOrder(r.db.QueryRow(ctx, query, platform, tradeOrderID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrOrderNotFound
		}
		return nil, err
	}
	return order, nil
}

func (r *postgresPlatformRepo) UpdateTradeOrderStatus(ctx context.Context, platform, tradeOrderID, status string, fulfilledAt *time.Time, metadata map[string]any) (*domain.TradeOrder, error) {
	metadataJSON, err := marshalJSON(metadata)
	if err != nil {
		return nil, err
	}

	query := `
		UPDATE platform_trade_orders
		SET status = $3,
			fulfilled_at = COALESCE($4, fulfilled_at),
			metadata = metadata || $5::jsonb,
			updated_at = $6
		WHERE platform = $1 AND trade_order_id = $2
		RETURNING id, tenant_id, platform, connection_id, internal_order_id, trade_order_id,
			status, is_sandbox, metadata, fulfilled_at, created_at, updated_at`

	return scanTradeOrder(r.db.QueryRow(ctx, query,
		platform,
		tradeOrderID,
		status,
		nullableTime(fulfilledAt),
		metadataJSON,
		time.Now().UTC(),
	))
}

func (r *postgresPlatformRepo) UpdateTradeOrderByInternalID(ctx context.Context, platform, internalOrderID, status, tradeOrderID string, fulfilledAt *time.Time, metadata map[string]any) (*domain.TradeOrder, error) {
	metadataJSON, err := marshalJSON(metadata)
	if err != nil {
		return nil, err
	}

	query := `
		UPDATE platform_trade_orders
		SET status = $3,
			trade_order_id = COALESCE(NULLIF($4, ''), trade_order_id),
			fulfilled_at = COALESCE($5, fulfilled_at),
			metadata = metadata || $6::jsonb,
			updated_at = $7
		WHERE platform = $1 AND internal_order_id = $2
		RETURNING id, tenant_id, platform, connection_id, internal_order_id, trade_order_id,
			status, is_sandbox, metadata, fulfilled_at, created_at, updated_at`

	return scanTradeOrder(r.db.QueryRow(ctx, query,
		platform,
		internalOrderID,
		status,
		tradeOrderID,
		nullableTime(fulfilledAt),
		metadataJSON,
		time.Now().UTC(),
	))
}

type scannable interface {
	Scan(dest ...any) error
}
