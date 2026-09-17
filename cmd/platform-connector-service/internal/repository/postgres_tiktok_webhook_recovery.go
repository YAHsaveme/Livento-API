package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// One event per claim keeps its lease fresh while a bounded batch is processed.
// Provider redelivery and all replicas compete for the same row lock and token.
const claimNextTikTokWebhookSQL = `
 WITH candidate AS (
   SELECT id FROM platform_webhook_events
   WHERE platform = 'tiktok' AND processing_attempts < $3
     AND ((processing_status IN ('pending', 'failed') AND next_attempt_at <= $1)
       OR (processing_status = 'processing' AND processing_lease_until <= $1))
   ORDER BY next_attempt_at, received_at, id
   FOR UPDATE SKIP LOCKED LIMIT 1
 )
 UPDATE platform_webhook_events AS event
 SET processing_status = 'processing', processing_attempts = processing_attempts + 1,
     processing_claim_token = $4, processing_lease_until = $2,
     last_processing_error = NULL, processed_at = NULL, updated_at = $1
 FROM candidate WHERE event.id = candidate.id
 RETURNING event.id, event.processing_claim_token, event.processing_attempts,
   event.platform, event.dedupe_key, event.event_type, COALESCE(event.user_open_id, ''),
   COALESCE(event.tenant_id::text, ''), COALESCE(event.platform_connection_id::text, ''),
   COALESCE(event.provider_subscription_id, ''), event.payload`

func (r *postgresPlatformRepo) ClaimNextTikTokWebhook(ctx context.Context, now, leaseUntil time.Time, maxAttempts int) (*domain.WebhookReplayClaim, error) {
	if !leaseUntil.After(now) || maxAttempts < 1 || maxAttempts > 100 {
		return nil, errors.New("invalid TikTok webhook recovery bounds")
	}
	var item domain.WebhookReplayClaim
	var raw []byte
	err := r.db.QueryRow(ctx, claimNextTikTokWebhookSQL, now.UTC(), leaseUntil.UTC(), maxAttempts, uuid.NewString()).Scan(
		&item.Claim.EventID, &item.Claim.ClaimToken, &item.Claim.Attempt,
		&item.Event.Platform, &item.Event.DedupeKey, &item.Event.EventType, &item.Event.UserOpenID,
		&item.Event.TenantID, &item.Event.PlatformConnectionID, &item.Event.ProviderSubscriptionID, &raw,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	item.Event.Payload, err = unmarshalJSON(raw)
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *postgresPlatformRepo) BindWebhookEventOwner(ctx context.Context, claim domain.WebhookEventClaim, owner domain.WebhookEventOwnership) error {
	if owner.TenantID == "" || owner.PlatformConnectionID == "" {
		return domain.ErrConnectionNotFound
	}
	tag, err := r.db.Exec(ctx, `
  UPDATE platform_webhook_events
  SET tenant_id = $3, platform_connection_id = $4
  WHERE id = $1 AND processing_claim_token = $2 AND processing_status = 'processing'
    AND (tenant_id IS NULL OR tenant_id = $3)
    AND (platform_connection_id IS NULL OR platform_connection_id = $4)`,
		claim.EventID, claim.ClaimToken, owner.TenantID, owner.PlatformConnectionID,
	)
	return webhookClaimResult(tag.RowsAffected(), err)
}

// Both provider and internal IDs, tenant, connection and sandbox must match the
// prepayment mapping. A late payment must never undo an already applied refund.
const updateTikTokTradeOrderSQL = `
 UPDATE platform_trade_orders AS orders
 SET status = CASE
       WHEN orders.status = 'REFUNDED' THEN orders.status
       WHEN orders.status = 'PARTIAL_REFUND' AND $7 = 'SUCCESS' THEN orders.status
       ELSE $7 END,
     fulfilled_at = COALESCE(orders.fulfilled_at, $8),
     metadata = orders.metadata || $9::jsonb, updated_at = $10
 WHERE orders.id = $1 AND orders.tenant_id = $2 AND orders.connection_id = $3
   AND orders.platform = 'tiktok' AND orders.internal_order_id = $4
   AND orders.trade_order_id = $5 AND orders.is_sandbox = $6
   AND EXISTS (SELECT 1 FROM platform_connections AS connections
     WHERE connections.id = orders.connection_id AND connections.tenant_id = orders.tenant_id
       AND connections.platform = 'tiktok')
 RETURNING orders.id, orders.tenant_id, orders.platform, orders.connection_id,
   orders.internal_order_id, orders.trade_order_id, orders.status, orders.is_sandbox,
   orders.metadata, orders.fulfilled_at, orders.created_at, orders.updated_at`

func (r *postgresPlatformRepo) UpdateTikTokTradeOrder(ctx context.Context, order *domain.TradeOrder, status string, fulfilledAt *time.Time, metadata map[string]any) (*domain.TradeOrder, error) {
	if order == nil || order.ID == "" || order.TenantID == "" || order.ConnectionID == "" || order.InternalOrderID == "" || order.TradeOrderID == "" || order.Platform != domain.PlatformTikTok {
		return nil, domain.ErrOrderNotFound
	}
	switch status {
	case domain.OrderStatusSuccess, domain.OrderStatusRefunded, domain.OrderStatusPartialRefund:
	default:
		return nil, domain.ErrValidation
	}
	raw, err := marshalJSON(metadata)
	if err != nil {
		return nil, err
	}
	return scanTradeOrder(r.db.QueryRow(ctx, updateTikTokTradeOrderSQL,
		order.ID, order.TenantID, order.ConnectionID, order.InternalOrderID,
		order.TradeOrderID, order.IsSandbox, status, nullableTime(fulfilledAt), raw, time.Now().UTC(),
	))
}

// A signed app-level revocation removes every matching TikTok connection, but
// must not overwrite a newer authorization committed while delivery was late.
func (r *postgresPlatformRepo) RevokeTikTokAuthorization(ctx context.Context, openID string, removedAt time.Time) error {
	if openID == "" || removedAt.IsZero() {
		return domain.ErrValidation
	}
	_, err := r.db.Exec(ctx, `
  UPDATE platform_connections
  SET status = 'disconnected', access_token = NULL, refresh_token = NULL,
      access_token_ciphertext = NULL, refresh_token_ciphertext = NULL,
      credential_key_id = NULL, updated_at = CURRENT_TIMESTAMP
  WHERE platform = 'tiktok' AND external_account_id = $1
    AND (CASE WHEN jsonb_typeof(metadata->'authorization_granted_at_unix') = 'number'
      THEN (metadata->>'authorization_granted_at_unix')::numeric
      ELSE extract(epoch FROM created_at) END) <= $2`, openID, removedAt.Unix())
	return err
}

func (r *postgresPlatformRepo) GetTikTokWebhookActivity(ctx context.Context, tenantID, connectionID string) (*domain.TikTokWebhookActivity, error) {
	if tenantID == "" || connectionID == "" {
		return nil, domain.ErrConnectionNotFound
	}
	var activity domain.TikTokWebhookActivity
	var receivedAt, processedAt sql.NullTime
	err := r.db.QueryRow(ctx, `
  SELECT COUNT(*), COUNT(*) FILTER (WHERE processing_status='pending'),
    COUNT(*) FILTER (WHERE processing_status='processing'), COUNT(*) FILTER (WHERE processing_status='failed'),
    MAX(received_at), MAX(processed_at)
  FROM platform_webhook_events
  WHERE platform='tiktok' AND tenant_id=$1 AND platform_connection_id=$2`, tenantID, connectionID).Scan(
		&activity.ReceivedCount, &activity.PendingCount, &activity.ProcessingCount,
		&activity.FailedCount, &receivedAt, &processedAt,
	)
	if err != nil {
		return nil, err
	}
	activity.LastReceivedAt, activity.LastProcessedAt = timePtr(receivedAt), timePtr(processedAt)
	return &activity, nil
}
