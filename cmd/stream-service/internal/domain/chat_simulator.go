package domain

import (
	"context"
	"errors"
	"time"
)

const (
	PlatformFacebook  = "facebook"
	PlatformYouTube   = "youtube"
	PlatformSimulator = "simulator"
	PlatformCustom    = "custom"
)

const (
	EventChatMessageReceived = "stream.chat.message.received"
	EventChatBatchSimulated  = "stream.chat.batch.simulated"
)

type ChatMessageType string

const (
	ChatMessageTypeComment         ChatMessageType = "comment"
	ChatMessageTypeQuestion        ChatMessageType = "question"
	ChatMessageTypeProductInterest ChatMessageType = "product_interest"
	ChatMessageTypePurchaseIntent  ChatMessageType = "purchase_intent"
	ChatMessageTypeGift            ChatMessageType = "gift"
	ChatMessageTypeLike            ChatMessageType = "like"
	ChatMessageTypeFollow          ChatMessageType = "follow"
	ChatMessageTypeShare           ChatMessageType = "share"
	ChatMessageTypeModerationFlag  ChatMessageType = "moderation_flag"
)

type ChatSentiment string

const (
	ChatSentimentPositive ChatSentiment = "positive"
	ChatSentimentNeutral  ChatSentiment = "neutral"
	ChatSentimentNegative ChatSentiment = "negative"
	ChatSentimentMixed    ChatSentiment = "mixed"
)

var ErrChatSimulatorDisabled = errors.New("chat simulator is disabled")

type SimulatedChatMessage struct {
	ID                string          `json:"id"`
	TenantID          string          `json:"tenant_id"`
	SessionID         string          `json:"session_id"`
	Platform          string          `json:"platform"`
	ExternalMessageID string          `json:"external_message_id,omitempty"`
	UserID            string          `json:"user_id"`
	Username          string          `json:"username"`
	DisplayName       string          `json:"display_name,omitempty"`
	AvatarURL         string          `json:"avatar_url,omitempty"`
	Message           string          `json:"message"`
	MessageType       ChatMessageType `json:"message_type"`
	Language          string          `json:"language,omitempty"`
	Sentiment         ChatSentiment   `json:"sentiment"`
	Priority          int             `json:"priority"`
	IsVIP             bool            `json:"is_vip"`
	IsModerator       bool            `json:"is_moderator"`
	GiftName          string          `json:"gift_name,omitempty"`
	GiftValue         int             `json:"gift_value,omitempty"`
	ProductID         string          `json:"product_id,omitempty"`
	Metadata          map[string]any  `json:"metadata,omitempty"`
	OccurredAt        time.Time       `json:"occurred_at"`
	CreatedBy         string          `json:"created_by,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
}

type SimulatedViewer struct {
	UserID      string `json:"user_id,omitempty"`
	Username    string `json:"username,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	IsVIP       bool   `json:"is_vip,omitempty"`
}

type SimulateChatMessageRequest struct {
	Platform          string          `json:"platform,omitempty"`
	ExternalMessageID string          `json:"external_message_id,omitempty"`
	UserID            string          `json:"user_id,omitempty"`
	Username          string          `json:"username,omitempty"`
	DisplayName       string          `json:"display_name,omitempty"`
	AvatarURL         string          `json:"avatar_url,omitempty"`
	Message           string          `json:"message,omitempty"`
	MessageType       ChatMessageType `json:"message_type,omitempty"`
	Language          string          `json:"language,omitempty"`
	Sentiment         ChatSentiment   `json:"sentiment,omitempty"`
	Priority          int             `json:"priority,omitempty"`
	IsVIP             bool            `json:"is_vip,omitempty"`
	IsModerator       bool            `json:"is_moderator,omitempty"`
	GiftName          string          `json:"gift_name,omitempty"`
	GiftValue         int             `json:"gift_value,omitempty"`
	ProductID         string          `json:"product_id,omitempty"`
	Metadata          map[string]any  `json:"metadata,omitempty"`
	OccurredAt        *time.Time      `json:"occurred_at,omitempty"`
}

type SimulateChatBatchRequest struct {
	Messages []SimulateChatMessageRequest `json:"messages"`
}

type ChatScenario string

const (
	ChatScenarioMixedLive       ChatScenario = "mixed_live"
	ChatScenarioProductShowcase ChatScenario = "product_showcase"
	ChatScenarioFlashSale       ChatScenario = "flash_sale"
	ChatScenarioFAQ             ChatScenario = "faq"
	ChatScenarioVIPGifts        ChatScenario = "vip_gifts"
	ChatScenarioModerationEdge  ChatScenario = "moderation_edge"
)

type SimulateChatScenarioRequest struct {
	Scenario     ChatScenario      `json:"scenario,omitempty"`
	Count        int               `json:"count,omitempty"`
	Seed         int64             `json:"seed,omitempty"`
	Platform     string            `json:"platform,omitempty"`
	Language     string            `json:"language,omitempty"`
	ViewerPool   []SimulatedViewer `json:"viewer_pool,omitempty"`
	ProductIDs   []string          `json:"product_ids,omitempty"`
	MessageTypes []ChatMessageType `json:"message_types,omitempty"`
	Metadata     map[string]any    `json:"metadata,omitempty"`
}

type SimulateChatBatchResponse struct {
	Count    int                     `json:"count"`
	Messages []*SimulatedChatMessage `json:"messages"`
}

type ChatEventFilter struct {
	TenantID  string
	SessionID string
	Limit     int
	Offset    int
}

type ChatEventRepository interface {
	CreateChatEvent(ctx context.Context, event *SimulatedChatMessage) error
	ListChatEvents(ctx context.Context, filter ChatEventFilter) ([]*SimulatedChatMessage, error)
}

type ChatEventPublisher interface {
	PublishChatEvent(ctx context.Context, event *SimulatedChatMessage) error
}

type ChatSimulatorUsecase interface {
	SimulateMessage(ctx context.Context, tenantID, sessionID, actorID string, req SimulateChatMessageRequest) (*SimulatedChatMessage, error)
	SimulateBatch(ctx context.Context, tenantID, sessionID, actorID string, req SimulateChatBatchRequest) (*SimulateChatBatchResponse, error)
	SimulateScenario(ctx context.Context, tenantID, sessionID, actorID string, req SimulateChatScenarioRequest) (*SimulateChatBatchResponse, error)
	ListMessages(ctx context.Context, tenantID, sessionID string, limit, offset int) ([]*SimulatedChatMessage, error)
}

func (t ChatMessageType) Valid() bool {
	switch t {
	case ChatMessageTypeComment,
		ChatMessageTypeQuestion,
		ChatMessageTypeProductInterest,
		ChatMessageTypePurchaseIntent,
		ChatMessageTypeGift,
		ChatMessageTypeLike,
		ChatMessageTypeFollow,
		ChatMessageTypeShare,
		ChatMessageTypeModerationFlag:
		return true
	default:
		return false
	}
}

func (s ChatSentiment) Valid() bool {
	switch s {
	case ChatSentimentPositive, ChatSentimentNeutral, ChatSentimentNegative, ChatSentimentMixed:
		return true
	default:
		return false
	}
}

func IsValidChatSourcePlatform(platform string) bool {
	switch platform {
	case PlatformTikTok, PlatformFacebook, PlatformYouTube, PlatformSimulator, PlatformCustom:
		return true
	default:
		return false
	}
}
