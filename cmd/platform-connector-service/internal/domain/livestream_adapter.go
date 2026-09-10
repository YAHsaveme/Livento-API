package domain

import (
	"context"
	"time"
)

const (
	PlatformAPI       = "api"
	PlatformSimulator = "simulator"
	PlatformCustom    = "custom"
)

const (
	LivestreamEventChatMessage     = "chat_message"
	LivestreamEventQuestion        = "question"
	LivestreamEventProductInterest = "product_interest"
	LivestreamEventPurchaseIntent  = "purchase_intent"
	LivestreamEventGift            = "gift"
	LivestreamEventLike            = "like"
	LivestreamEventFollow          = "follow"
	LivestreamEventShare           = "share"
	LivestreamEventStreamStatus    = "stream_status"
	LivestreamEventModerationFlag  = "moderation_flag"
	LivestreamEventUnknown         = "unknown"
)

type PlatformLivestreamRouteRequest struct {
	TenantID             string         `json:"tenant_id"`
	SessionID            string         `json:"session_id,omitempty"`
	StreamID             string         `json:"stream_id,omitempty"`
	Platform             string         `json:"platform,omitempty"`
	PlatformConnectionID string         `json:"platform_connection_id,omitempty"`
	PlatformAccountID    string         `json:"platform_account_id,omitempty"`
	Source               string         `json:"source,omitempty"`
	EventID              string         `json:"event_id,omitempty"`
	RequestID            string         `json:"request_id,omitempty"`
	CorrelationID        string         `json:"correlation_id,omitempty"`
	IdempotencyKey       string         `json:"idempotency_key,omitempty"`
	ReceivedAt           string         `json:"received_at,omitempty"`
	Payload              map[string]any `json:"payload"`
	Metadata             map[string]any `json:"metadata,omitempty"`
}

type PlatformLivestreamRouteResult struct {
	Status     string                     `json:"status"`
	Platform   string                     `json:"platform"`
	Count      int                        `json:"count"`
	Routed     int                        `json:"routed"`
	Duplicates int                        `json:"duplicates"`
	Skipped    []PlatformLivestreamSkip   `json:"skipped,omitempty"`
	Events     []CanonicalLivestreamEvent `json:"events,omitempty"`
	Results    []*IngestionResult         `json:"results,omitempty"`
}

type PlatformLivestreamSkip struct {
	EventID string `json:"event_id,omitempty"`
	Reason  string `json:"reason"`
}

type CanonicalLivestreamEvent struct {
	EventID              string                        `json:"event_id,omitempty"`
	RequestID            string                        `json:"request_id,omitempty"`
	CorrelationID        string                        `json:"correlation_id,omitempty"`
	IdempotencyKey       string                        `json:"idempotency_key,omitempty"`
	TenantID             string                        `json:"tenant_id"`
	SessionID            string                        `json:"session_id"`
	StreamID             string                        `json:"stream_id"`
	Platform             string                        `json:"platform"`
	PlatformConnectionID string                        `json:"platform_connection_id,omitempty"`
	PlatformAccountID    string                        `json:"platform_account_id,omitempty"`
	Source               string                        `json:"source,omitempty"`
	PlatformEventID      string                        `json:"platform_event_id,omitempty"`
	EventType            string                        `json:"event_type"`
	MessageType          string                        `json:"message_type,omitempty"`
	Message              CanonicalLivestreamMessage    `json:"message,omitempty"`
	Viewer               CanonicalLivestreamViewer     `json:"viewer,omitempty"`
	Commerce             CanonicalLivestreamCommerce   `json:"commerce,omitempty"`
	Engagement           CanonicalLivestreamEngagement `json:"engagement,omitempty"`
	ReceivedAt           time.Time                     `json:"received_at"`
	Metadata             map[string]any                `json:"metadata,omitempty"`
}

type CanonicalLivestreamMessage struct {
	ID             string `json:"id,omitempty"`
	Text           string `json:"text,omitempty"`
	NormalizedText string `json:"normalized_text,omitempty"`
	Language       string `json:"language,omitempty"`
}

type CanonicalLivestreamViewer struct {
	PlatformUserID string `json:"platform_user_id,omitempty"`
	Username       string `json:"username,omitempty"`
	DisplayName    string `json:"display_name,omitempty"`
	AvatarURL      string `json:"avatar_url,omitempty"`
	IsVIP          bool   `json:"is_vip,omitempty"`
	IsModerator    bool   `json:"is_moderator,omitempty"`
}

type CanonicalLivestreamCommerce struct {
	ProductRefs []CanonicalProductRef `json:"product_refs,omitempty"`
	OrderID     string                `json:"order_id,omitempty"`
	CartID      string                `json:"cart_id,omitempty"`
}

type CanonicalProductRef struct {
	ProductID         string `json:"product_id,omitempty"`
	SKU               string `json:"sku,omitempty"`
	ExternalProductID string `json:"external_product_id,omitempty"`
	VariantID         string `json:"variant_id,omitempty"`
}

type CanonicalLivestreamEngagement struct {
	GiftID      string `json:"gift_id,omitempty"`
	GiftName    string `json:"gift_name,omitempty"`
	GiftValue   int    `json:"gift_value,omitempty"`
	LikeCount   int    `json:"like_count,omitempty"`
	ShareCount  int    `json:"share_count,omitempty"`
	FollowCount int    `json:"follow_count,omitempty"`
}

type PlatformLivestreamAdapterRouter interface {
	RouteLivestreamEvent(ctx context.Context, req PlatformLivestreamRouteRequest) (*PlatformLivestreamRouteResult, error)
}
