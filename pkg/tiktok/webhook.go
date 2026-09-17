package tiktok

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	EventAuthorizationRemoved                 = "authorization.removed"
	EventPostPublishComplete                  = "post.publish.complete"
	EventPostPublishFailed                    = "post.publish.failed"
	EventPostPublishInboxDelivered            = "post.publish.inbox_delivered"
	EventPostPublishPubliclyAvailable         = "post.publish.publicly_available"
	EventPostPublishNoLongerPubliclyAvailable = "post.publish.no_longer_publicaly_available"

	EventOrderRedeemSuccess   = "minis.trade_order.redeem.success"
	EventOrderRefundSuccess   = "minis.trade_order.redeem.refund_success"
	EventOrderRefundFail      = "minis.trade_order.redeem.refund_fail"
	EventOrderRefundTraceback = "minis.trade_order.redeem.refund_traceback"
)

// WebhookPayload is the envelope TikTok sends to the callback URL.
type WebhookPayload struct {
	ClientKey  string `json:"client_key"`
	Event      string `json:"event"`
	CreateTime int64  `json:"create_time"`
	UserOpenID string `json:"user_openid"`
	Content    string `json:"content"`
}

// OrderRedeemContent is parsed from WebhookPayload.Content for payment events.
type OrderRedeemContent struct {
	TradeOrderID string `json:"trade_order_id"`
	OrderID      string `json:"order_id"`
	IsSandbox    bool   `json:"is_sandbox"`
	RefundAmount int    `json:"refund_amount"`
}

// ParseOrderRedeemContent unmarshals the webhook content JSON string.
func ParseOrderRedeemContent(content string) (*OrderRedeemContent, error) {
	var parsed OrderRedeemContent
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		return nil, fmt.Errorf("parse order redeem content: %w", err)
	}
	return &parsed, nil
}

// VerifyWebhookSignature validates TikTok-Signature header (t=timestamp,s=signature).
func VerifyWebhookSignature(clientSecret, signatureHeader, rawBody string) error {
	parts := strings.Split(signatureHeader, ",")
	if len(parts) != 2 {
		return fmt.Errorf("invalid TikTok-Signature header: %s", signatureHeader)
	}

	var timestamp, signature string
	for _, part := range parts {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			timestamp = kv[1]
		case "s":
			signature = kv[1]
		}
	}

	if timestamp == "" || signature == "" {
		return fmt.Errorf("missing timestamp or signature in TikTok-Signature header")
	}

	var ts int64
	if _, err := fmt.Sscanf(timestamp, "%d", &ts); err != nil {
		return fmt.Errorf("invalid timestamp: %w", err)
	}

	if diff := time.Now().Unix() - ts; diff > 300 || diff < -300 {
		return fmt.Errorf("webhook timestamp out of range: diff=%ds", diff)
	}

	signedPayload := timestamp + "." + rawBody
	mac := hmac.New(sha256.New, []byte(clientSecret))
	mac.Write([]byte(signedPayload))
	expectedSignature := hex.EncodeToString(mac.Sum(nil))

	if !hmac.Equal([]byte(expectedSignature), []byte(signature)) {
		return fmt.Errorf("webhook signature mismatch")
	}
	return nil
}
