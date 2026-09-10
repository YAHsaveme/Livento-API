package usecase

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"log/slog"
	"strings"
	"time"
)

const (
	platformAdapterVersion = "1.0"
	maxAdapterBatchSize    = 100
)

type ChatMessageIngestor interface {
	IngestChatMessage(ctx context.Context, req domain.ChatMessageRequest) (*domain.IngestionResult, error)
}

type LivestreamPlatformAdapter interface {
	Platform() string
	Normalize(ctx context.Context, req domain.PlatformLivestreamRouteRequest) ([]domain.CanonicalLivestreamEvent, error)
}

type PlatformAdapterRouter struct {
	ingestor ChatMessageIngestor
	adapters map[string]LivestreamPlatformAdapter
	clock    Clock
	logger   *slog.Logger
}

func NewPlatformAdapterRouter(ingestor ChatMessageIngestor, logger *slog.Logger, clock Clock) *PlatformAdapterRouter {
	if clock == nil {
		clock = realClock{}
	}
	if logger == nil {
		logger = slog.Default()
	}

	router := &PlatformAdapterRouter{
		ingestor: ingestor,
		adapters: make(map[string]LivestreamPlatformAdapter),
		clock:    clock,
		logger:   logger,
	}
	for _, adapter := range []LivestreamPlatformAdapter{
		newGenericLivestreamAdapter(domain.PlatformTikTok, clock),
		newGenericLivestreamAdapter(domain.PlatformTikTokShop, clock),
		newGenericLivestreamAdapter(domain.PlatformFacebook, clock),
		newGenericLivestreamAdapter(domain.PlatformYouTube, clock),
		newGenericLivestreamAdapter(domain.PlatformInstagram, clock),
		newGenericLivestreamAdapter(domain.PlatformTwitch, clock),
		newGenericLivestreamAdapter(domain.PlatformShopee, clock),
		newGenericLivestreamAdapter(domain.PlatformLazada, clock),
		newGenericLivestreamAdapter(domain.PlatformZalo, clock),
		newGenericLivestreamAdapter(domain.PlatformX, clock),
		newGenericLivestreamAdapter(domain.PlatformLinkedIn, clock),
		newGenericLivestreamAdapter(domain.PlatformKick, clock),
		newGenericLivestreamAdapter(domain.PlatformAPI, clock),
		newGenericLivestreamAdapter(domain.PlatformSimulator, clock),
		newGenericLivestreamAdapter(domain.PlatformCustom, clock),
	} {
		router.adapters[adapter.Platform()] = adapter
	}
	return router
}

func (r *PlatformAdapterRouter) RouteLivestreamEvent(ctx context.Context, req domain.PlatformLivestreamRouteRequest) (*domain.PlatformLivestreamRouteResult, error) {
	if r.ingestor == nil {
		return nil, fmt.Errorf("platform adapter router requires chat message ingestor")
	}

	req = normalizeRouteRequest(req)
	if err := validateRouteRequest(req); err != nil {
		return nil, err
	}

	adapter, ok := r.adapters[req.Platform]
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrUnsupportedPlatform, req.Platform)
	}

	events, err := adapter.Normalize(ctx, req)
	if err != nil {
		return nil, err
	}

	result := &domain.PlatformLivestreamRouteResult{
		Status:   "accepted",
		Platform: req.Platform,
		Count:    len(events),
		Events:   events,
		Results:  make([]*domain.IngestionResult, 0, len(events)),
	}

	for _, event := range events {
		if !isAIRoutableLivestreamEvent(event) {
			result.Skipped = append(result.Skipped, domain.PlatformLivestreamSkip{
				EventID: event.EventID,
				Reason:  "event is not useful for AI chat context",
			})
			continue
		}

		chatReq := canonicalEventToChatRequest(event)
		if normalizeText(firstNonEmpty(chatReq.Message, chatReq.Text)) == "" {
			result.Skipped = append(result.Skipped, domain.PlatformLivestreamSkip{
				EventID: event.EventID,
				Reason:  "normalized event has no AI-routable text",
			})
			continue
		}

		ingestionResult, err := r.ingestor.IngestChatMessage(ctx, chatReq)
		if err != nil {
			return nil, fmt.Errorf("route livestream event %s: %w", event.EventID, err)
		}
		result.Results = append(result.Results, ingestionResult)
		if ingestionResult.Duplicate {
			result.Duplicates++
			continue
		}
		result.Routed++
	}

	if result.Routed == 0 && result.Duplicates > 0 && len(result.Skipped) == 0 {
		result.Status = "duplicate"
	}
	if result.Routed == 0 && result.Duplicates == 0 {
		result.Status = "skipped"
	}

	r.logger.Info("livestream platform events routed",
		"platform", result.Platform,
		"count", result.Count,
		"routed", result.Routed,
		"duplicates", result.Duplicates,
		"skipped", len(result.Skipped),
	)
	return result, nil
}

func normalizeRouteRequest(req domain.PlatformLivestreamRouteRequest) domain.PlatformLivestreamRouteRequest {
	req.Platform = normalizeAdapterPlatform(firstNonEmpty(req.Platform, req.Source))
	if req.Platform == "" {
		req.Platform = domain.PlatformAPI
	}
	req.Source = firstNonEmpty(req.Source, req.Platform)
	req.TenantID = firstNonEmpty(req.TenantID, lookupString(req.Payload, "tenant_id", "tenant.id", "payload.tenant_id", "metadata.tenant_id"))
	req.SessionID = firstNonEmpty(req.SessionID, req.StreamID, lookupString(req.Payload, "session_id", "stream_id", "live_id", "room_id", "payload.session_id", "payload.stream_id"))
	req.StreamID = firstNonEmpty(req.StreamID, req.SessionID)
	req.EventID = strings.TrimSpace(req.EventID)
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.CorrelationID = strings.TrimSpace(req.CorrelationID)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	req.ReceivedAt = strings.TrimSpace(req.ReceivedAt)
	return req
}

func validateRouteRequest(req domain.PlatformLivestreamRouteRequest) error {
	if req.TenantID == "" {
		return &ValidationError{Message: "tenant_id is required"}
	}
	if req.SessionID == "" {
		return &ValidationError{Message: "session_id or stream_id is required"}
	}
	if req.Platform == "" {
		return &ValidationError{Message: "platform is required"}
	}
	if len(req.Payload) == 0 {
		return &ValidationError{Message: "payload is required"}
	}
	return nil
}

func normalizeAdapterPlatform(platform string) string {
	normalized := strings.ToLower(strings.TrimSpace(platform))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	switch normalized {
	case "", "api", "livento", "internal":
		return domain.PlatformAPI
	case "tiktok", "tik_tok", "tiktok_live":
		return domain.PlatformTikTok
	case "tiktok_shop", "tiktokshop", "tt_shop":
		return domain.PlatformTikTokShop
	case "facebook", "facebook_live", "fb", "meta":
		return domain.PlatformFacebook
	case "youtube", "you_tube", "youtube_live", "yt":
		return domain.PlatformYouTube
	case "instagram", "instagram_live", "ig":
		return domain.PlatformInstagram
	case "twitch", "twitch_live":
		return domain.PlatformTwitch
	case "shopee", "shopee_live":
		return domain.PlatformShopee
	case "lazada", "lazada_live", "lazlive":
		return domain.PlatformLazada
	case "zalo", "zalo_oa":
		return domain.PlatformZalo
	case "x", "twitter", "twitter_live":
		return domain.PlatformX
	case "linkedin", "linkedin_live":
		return domain.PlatformLinkedIn
	case "kick", "kick_live":
		return domain.PlatformKick
	case "sim", "simulator", "test":
		return domain.PlatformSimulator
	case "custom", "webhook", "partner":
		return domain.PlatformCustom
	default:
		return normalized
	}
}

func isAIRoutableLivestreamEvent(event domain.CanonicalLivestreamEvent) bool {
	if normalizeText(firstNonEmpty(event.Message.NormalizedText, event.Message.Text)) != "" {
		return true
	}

	switch event.EventType {
	case domain.LivestreamEventGift,
		domain.LivestreamEventLike,
		domain.LivestreamEventFollow,
		domain.LivestreamEventShare,
		domain.LivestreamEventQuestion,
		domain.LivestreamEventProductInterest,
		domain.LivestreamEventPurchaseIntent,
		domain.LivestreamEventModerationFlag:
		return true
	default:
		return false
	}
}

func canonicalEventToChatRequest(event domain.CanonicalLivestreamEvent) domain.ChatMessageRequest {
	message := normalizeText(firstNonEmpty(event.Message.NormalizedText, event.Message.Text, syntheticLivestreamText(event)))
	platformMessageID := firstNonEmpty(event.Message.ID, event.PlatformEventID, event.EventID)

	return domain.ChatMessageRequest{
		EventID:              event.EventID,
		RequestID:            event.RequestID,
		CorrelationID:        event.CorrelationID,
		IdempotencyKey:       event.IdempotencyKey,
		TenantID:             event.TenantID,
		SessionID:            event.SessionID,
		StreamID:             event.StreamID,
		Platform:             event.Platform,
		PlatformConnectionID: event.PlatformConnectionID,
		PlatformAccountID:    event.PlatformAccountID,
		PlatformMessageID:    platformMessageID,
		MessageID:            platformMessageID,
		UserID:               event.Viewer.PlatformUserID,
		UserName:             firstNonEmpty(event.Viewer.Username, event.Viewer.DisplayName),
		Message:              message,
		Text:                 message,
		Language:             event.Message.Language,
		Timestamp:            event.ReceivedAt.Format(time.RFC3339Nano),
		Metadata:             canonicalEventMetadata(event),
	}
}

func syntheticLivestreamText(event domain.CanonicalLivestreamEvent) string {
	switch event.EventType {
	case domain.LivestreamEventGift:
		giftName := firstNonEmpty(event.Engagement.GiftName, event.Engagement.GiftID, "gift")
		if event.Engagement.GiftValue > 0 {
			return fmt.Sprintf("Sent gift %s worth %d", giftName, event.Engagement.GiftValue)
		}
		return "Sent gift " + giftName
	case domain.LivestreamEventLike:
		if event.Engagement.LikeCount > 0 {
			return fmt.Sprintf("Liked the livestream %d times", event.Engagement.LikeCount)
		}
		return "Liked the livestream"
	case domain.LivestreamEventFollow:
		return "Followed the livestream"
	case domain.LivestreamEventShare:
		if event.Engagement.ShareCount > 0 {
			return fmt.Sprintf("Shared the livestream %d times", event.Engagement.ShareCount)
		}
		return "Shared the livestream"
	case domain.LivestreamEventProductInterest:
		if productID := firstProductID(event.Commerce.ProductRefs); productID != "" {
			return "Interested in product " + productID
		}
		return "Interested in a product"
	case domain.LivestreamEventPurchaseIntent:
		if productID := firstProductID(event.Commerce.ProductRefs); productID != "" {
			return "Wants to buy product " + productID
		}
		return "Wants to buy"
	case domain.LivestreamEventQuestion:
		return "Asked a question"
	case domain.LivestreamEventModerationFlag:
		return "Message was flagged for moderation"
	default:
		return ""
	}
}
