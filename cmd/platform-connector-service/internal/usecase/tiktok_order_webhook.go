package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

func isTikTokOrderEvent(event domain.WebhookEventRecord) bool {
	return event.Platform == domain.PlatformTikTok && strings.HasPrefix(event.EventType, "minis.trade_order.")
}

// Only exact content and identity already stored after signature verification
// may enter recovery. Do not reconstruct or re-verify the expired HTTP signature.
func tikTokPayloadFromEvent(event domain.WebhookEventRecord) tiktok.WebhookPayload {
	content, _ := event.Payload["content"].(string)
	clientKey, _ := event.Payload["client_key"].(string)
	var createdAt int64
	switch value := event.Payload["create_time"].(type) {
	case int64:
		createdAt = value
	case int:
		createdAt = int64(value)
	case float64:
		createdAt = int64(value)
	case json.Number:
		createdAt, _ = value.Int64()
	}
	return tiktok.WebhookPayload{Event: event.EventType, UserOpenID: event.UserOpenID, Content: content, ClientKey: clientKey, CreateTime: createdAt}
}

func (p webhookProcessor) resolveTikTokWebhookOrder(ctx context.Context, payload tiktok.WebhookPayload) (*domain.TradeOrder, error) {
	content, err := tiktok.ParseOrderRedeemContent(payload.Content)
	if err != nil || strings.TrimSpace(content.OrderID) == "" || strings.TrimSpace(content.TradeOrderID) == "" {
		return nil, fmt.Errorf("%w: TikTok order mapping is incomplete", domain.ErrValidation)
	}
	order, err := p.repo.GetTradeOrderByTradeOrderID(ctx, domain.PlatformTikTok, content.TradeOrderID)
	if err != nil {
		return nil, err
	}
	if order == nil || order.TenantID == "" || order.ConnectionID == "" || order.Platform != domain.PlatformTikTok || order.InternalOrderID != content.OrderID || order.TradeOrderID != content.TradeOrderID || order.IsSandbox != content.IsSandbox {
		return nil, domain.ErrOrderNotFound
	}
	connection, err := p.repo.GetConnection(ctx, order.TenantID, order.ConnectionID)
	if err != nil {
		return nil, err
	}
	if connection == nil || connection.ID != order.ConnectionID || connection.TenantID != order.TenantID || connection.Platform != domain.PlatformTikTok {
		return nil, domain.ErrOrderNotFound
	}
	// Empty user_openid is supported. If supplied it must agree with the
	// prepayment connection identity; it can never choose another tenant.
	if payload.UserOpenID != "" && payload.UserOpenID != connection.ExternalAccountID {
		return nil, domain.ErrOrderNotFound
	}
	return order, nil
}

func (p webhookProcessor) applyTikTokOrderWebhook(ctx context.Context, payload tiktok.WebhookPayload) error {
	order, err := p.resolveTikTokWebhookOrder(ctx, payload)
	if err != nil {
		return err
	}
	content, _ := tiktok.ParseOrderRedeemContent(payload.Content)
	metadata := map[string]any{"last_webhook_event": payload.Event}
	var fulfilledAt *time.Time
	status := domain.OrderStatusSuccess
	switch payload.Event {
	case tiktok.EventOrderRedeemSuccess:
		now := p.clock.Now()
		fulfilledAt = &now
		metadata["fulfilled_via"] = "webhook"
	case tiktok.EventOrderRefundSuccess:
		status = domain.OrderStatusRefunded
		metadata["refund_amount"] = content.RefundAmount
	case tiktok.EventOrderRefundTraceback:
		status = domain.OrderStatusPartialRefund
		metadata["refund_amount"] = content.RefundAmount
	default:
		return domain.ErrValidation
	}
	if content.RefundAmount < 0 {
		return fmt.Errorf("%w: negative refund amount", domain.ErrValidation)
	}
	_, err = p.repo.UpdateTikTokTradeOrder(ctx, order, status, fulfilledAt, metadata)
	return err
}
