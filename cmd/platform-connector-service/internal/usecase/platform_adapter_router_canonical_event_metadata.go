package usecase

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strconv"
	"strings"
)

func canonicalEventMetadata(event domain.CanonicalLivestreamEvent) map[string]any {
	metadata := sanitizeLivestreamMetadata(event.Metadata)
	metadata["platform_adapter_version"] = platformAdapterVersion
	metadata["platform_event_type"] = event.EventType
	metadata["message_type"] = firstNonEmpty(event.MessageType, event.EventType)
	metadata["canonical_event_id"] = event.EventID
	if event.PlatformEventID != "" {
		metadata["platform_event_id"] = event.PlatformEventID
	}
	if event.Viewer.IsVIP {
		metadata["viewer_is_vip"] = true
	}
	if event.Viewer.IsModerator {
		metadata["viewer_is_moderator"] = true
	}
	if event.Engagement.GiftID != "" {
		metadata["gift_id"] = event.Engagement.GiftID
	}
	if event.Engagement.GiftName != "" {
		metadata["gift_name"] = event.Engagement.GiftName
	}
	if event.Engagement.GiftValue > 0 {
		metadata["gift_value"] = event.Engagement.GiftValue
	}
	if event.Engagement.LikeCount > 0 {
		metadata["like_count"] = event.Engagement.LikeCount
	}
	if event.Engagement.ShareCount > 0 {
		metadata["share_count"] = event.Engagement.ShareCount
	}
	if event.Engagement.FollowCount > 0 {
		metadata["follow_count"] = event.Engagement.FollowCount
	}
	if event.Commerce.OrderID != "" {
		metadata["order_id"] = event.Commerce.OrderID
	}
	if event.Commerce.CartID != "" {
		metadata["cart_id"] = event.Commerce.CartID
	}
	addProductMetadata(metadata, event.Commerce.ProductRefs)
	return metadata
}

func sanitizeLivestreamMetadata(metadata map[string]any) map[string]any {
	sanitized := make(map[string]any)
	for key, value := range metadata {
		normalizedKey := strings.ToLower(strings.TrimSpace(key))
		if normalizedKey == "" || isSensitiveMetadataKey(normalizedKey) {
			continue
		}
		switch typed := value.(type) {
		case string:
			trimmed := strings.TrimSpace(typed)
			if trimmed == "" {
				continue
			}
			if len(trimmed) > 512 {
				trimmed = trimmed[:512]
			}
			sanitized[key] = trimmed
		case bool:
			sanitized[key] = typed
		case int:
			sanitized[key] = typed
		case int64:
			sanitized[key] = typed
		case float64:
			sanitized[key] = typed
		case float32:
			sanitized[key] = typed
		}
	}
	return sanitized
}

func isSensitiveMetadataKey(key string) bool {
	sensitiveParts := []string{
		"token", "secret", "password", "credential", "cookie", "authorization",
		"signature", "raw", "payload", "access_key", "refresh_key", "private_key",
	}
	for _, part := range sensitiveParts {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

func addProductMetadata(metadata map[string]any, refs []domain.CanonicalProductRef) {
	if len(refs) == 0 {
		return
	}

	productIDs := make([]string, 0, len(refs))
	productRefs := make([]map[string]string, 0, len(refs))
	for _, ref := range refs {
		if ref.ProductID != "" {
			productIDs = append(productIDs, ref.ProductID)
		}
		item := make(map[string]string)
		if ref.ProductID != "" {
			item["product_id"] = ref.ProductID
		}
		if ref.SKU != "" {
			item["sku"] = ref.SKU
		}
		if ref.ExternalProductID != "" {
			item["external_product_id"] = ref.ExternalProductID
		}
		if ref.VariantID != "" {
			item["variant_id"] = ref.VariantID
		}
		if len(item) > 0 {
			productRefs = append(productRefs, item)
		}
	}
	if len(productIDs) > 0 {
		metadata["product_id"] = productIDs[0]
		metadata["product_ids"] = productIDs
	}
	if len(productRefs) > 0 {
		metadata["product_refs"] = productRefs
	}
}

func firstProductID(refs []domain.CanonicalProductRef) string {
	for _, ref := range refs {
		if ref.ProductID != "" {
			return ref.ProductID
		}
		if ref.SKU != "" {
			return ref.SKU
		}
		if ref.ExternalProductID != "" {
			return ref.ExternalProductID
		}
	}
	return ""
}

type genericLivestreamAdapter struct {
	platform string
	clock    Clock
	profile  livestreamAdapterProfile
}

type livestreamAdapterProfile struct {
	textPaths        []string
	messageIDPaths   []string
	userIDPaths      []string
	usernamePaths    []string
	displayPaths     []string
	avatarPaths      []string
	eventTypePaths   []string
	languagePaths    []string
	receivedAtPaths  []string
	vipPaths         []string
	moderatorPaths   []string
	giftIDPaths      []string
	giftNamePaths    []string
	giftValuePaths   []string
	likeCountPaths   []string
	shareCountPaths  []string
	followCountPaths []string
	orderIDPaths     []string
	cartIDPaths      []string
}

func newGenericLivestreamAdapter(platform string, clock Clock) genericLivestreamAdapter {
	return genericLivestreamAdapter{
		platform: platform,
		clock:    clock,
		profile:  livestreamProfile(platform),
	}
}

func (a genericLivestreamAdapter) Platform() string {
	return a.platform
}

func (a genericLivestreamAdapter) Normalize(ctx context.Context, req domain.PlatformLivestreamRouteRequest) ([]domain.CanonicalLivestreamEvent, error) {
	_ = ctx
	items := adapterPayloadItems(req.Payload)
	if len(items) > maxAdapterBatchSize {
		return nil, &ValidationError{Message: fmt.Sprintf("payload contains %d events, maximum is %d", len(items), maxAdapterBatchSize)}
	}

	events := make([]domain.CanonicalLivestreamEvent, 0, len(items))
	for idx, item := range items {
		event := a.normalizeItem(req, item, idx, len(items))
		events = append(events, event)
	}
	return events, nil
}

func (a genericLivestreamAdapter) normalizeItem(req domain.PlatformLivestreamRouteRequest, payload map[string]any, index, batchSize int) domain.CanonicalLivestreamEvent {
	profile := a.profile
	messageText := normalizeText(lookupString(payload, pathVariants(profile.textPaths)...))
	messageID := lookupString(payload, pathVariants(profile.messageIDPaths)...)
	platformEventID := firstNonEmpty(messageID, lookupString(payload, pathVariants([]string{"event_id", "id", "event.id"})...), req.EventID)
	eventType := normalizeLivestreamEventType(lookupString(payload, pathVariants(profile.eventTypePaths)...), messageText, payload)
	receivedAt := parseAdapterTimestamp(
		firstNonEmpty(lookupString(payload, pathVariants(profile.receivedAtPaths)...), req.ReceivedAt),
		a.clock.Now(),
	)
	platformHash := stableAdapterHash(req.TenantID, req.SessionID, req.Platform, platformEventID, messageText, strconv.Itoa(index), stablePayloadHash(payload))
	eventID := firstNonEmpty(req.EventID, "evt_"+platformHash)
	requestID := firstNonEmpty(req.RequestID, "req_"+stableAdapterHash(eventID, req.Platform, req.SessionID))
	idempotencyKey := req.IdempotencyKey
	if idempotencyKey != "" && batchSize > 1 {
		idempotencyKey = idempotencyKey + ":" + strconv.Itoa(index)
	}
	if idempotencyKey == "" {
		idempotencyKey = strings.Join([]string{"platform", req.TenantID, req.SessionID, req.Platform, firstNonEmpty(platformEventID, eventID)}, ":")
	}

	metadata := sanitizeLivestreamMetadata(req.Metadata)
	for key, value := range sanitizeLivestreamMetadata(lookupMap(payload, pathVariants([]string{"metadata", "context"})...)) {
		metadata[key] = value
	}
	if liveRoomID := lookupString(payload, pathVariants([]string{"room_id", "live_id", "live_room_id"})...); liveRoomID != "" {
		metadata["platform_live_room_id"] = liveRoomID
	}

	return domain.CanonicalLivestreamEvent{
		EventID:              eventID,
		RequestID:            requestID,
		CorrelationID:        req.CorrelationID,
		IdempotencyKey:       idempotencyKey,
		TenantID:             req.TenantID,
		SessionID:            req.SessionID,
		StreamID:             req.StreamID,
		Platform:             req.Platform,
		PlatformConnectionID: req.PlatformConnectionID,
		PlatformAccountID:    req.PlatformAccountID,
		Source:               req.Source,
		PlatformEventID:      platformEventID,
		EventType:            eventType,
		MessageType:          messageTypeForLivestreamEvent(eventType),
		Message: domain.CanonicalLivestreamMessage{
			ID:             messageID,
			Text:           messageText,
			NormalizedText: messageText,
			Language:       lookupString(payload, pathVariants(profile.languagePaths)...),
		},
		Viewer: domain.CanonicalLivestreamViewer{
			PlatformUserID: lookupString(payload, pathVariants(profile.userIDPaths)...),
			Username:       lookupString(payload, pathVariants(profile.usernamePaths)...),
			DisplayName:    lookupString(payload, pathVariants(profile.displayPaths)...),
			AvatarURL:      lookupString(payload, pathVariants(profile.avatarPaths)...),
			IsVIP:          lookupBool(payload, pathVariants(profile.vipPaths)...),
			IsModerator:    lookupBool(payload, pathVariants(profile.moderatorPaths)...),
		},
		Commerce: domain.CanonicalLivestreamCommerce{
			ProductRefs: extractProductRefs(payload),
			OrderID:     lookupString(payload, pathVariants(profile.orderIDPaths)...),
			CartID:      lookupString(payload, pathVariants(profile.cartIDPaths)...),
		},
		Engagement: domain.CanonicalLivestreamEngagement{
			GiftID:      lookupString(payload, pathVariants(profile.giftIDPaths)...),
			GiftName:    lookupString(payload, pathVariants(profile.giftNamePaths)...),
			GiftValue:   lookupInt(payload, pathVariants(profile.giftValuePaths)...),
			LikeCount:   lookupInt(payload, pathVariants(profile.likeCountPaths)...),
			ShareCount:  lookupInt(payload, pathVariants(profile.shareCountPaths)...),
			FollowCount: lookupInt(payload, pathVariants(profile.followCountPaths)...),
		},
		ReceivedAt: receivedAt,
		Metadata:   metadata,
	}
}
