package usecase

import (
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
)

func livestreamProfile(platform string) livestreamAdapterProfile {
	common := livestreamAdapterProfile{
		textPaths: []string{
			"message", "text", "comment", "content", "body",
			"message.text", "comment.text", "content.text",
		},
		messageIDPaths: []string{
			"message_id", "message.id", "message.mid", "comment_id", "comment.id", "id", "mid",
		},
		userIDPaths: []string{
			"user_id", "viewer_id", "platform_user_id", "open_id", "user.id", "user.open_id", "author.id", "sender.id", "from.id",
		},
		usernamePaths: []string{
			"username", "user_name", "nickname", "handle", "user.username", "user.unique_id", "user.nickname", "author.username", "from.username",
		},
		displayPaths: []string{
			"display_name", "name", "user.display_name", "user.nickname", "author.name", "from.name",
		},
		avatarPaths: []string{
			"avatar_url", "avatar", "user.avatar_url", "user.avatar", "author.avatar_url", "from.picture.data.url",
		},
		eventTypePaths: []string{
			"event_type", "event", "type", "kind", "message_type", "action",
		},
		languagePaths: []string{
			"language", "lang", "locale",
		},
		receivedAtPaths: []string{
			"received_at", "timestamp", "created_at", "create_time", "create_time_ms", "time",
		},
		vipPaths: []string{
			"is_vip", "vip", "viewer.is_vip", "user.is_vip", "badges.vip",
		},
		moderatorPaths: []string{
			"is_moderator", "moderator", "viewer.is_moderator", "user.is_moderator", "authorDetails.isChatModerator",
		},
		giftIDPaths: []string{
			"gift_id", "gift.id", "gift.gift_id",
		},
		giftNamePaths: []string{
			"gift_name", "gift.name", "giftName",
		},
		giftValuePaths: []string{
			"gift_value", "gift.value", "gift.diamond_count", "diamond_count", "coin_count",
		},
		likeCountPaths: []string{
			"like_count", "likes", "stats.like_count",
		},
		shareCountPaths: []string{
			"share_count", "shares", "stats.share_count",
		},
		followCountPaths: []string{
			"follow_count", "follows", "stats.follow_count",
		},
		orderIDPaths: []string{
			"order_id", "order.id", "trade_order_id",
		},
		cartIDPaths: []string{
			"cart_id", "cart.id",
		},
	}

	switch platform {
	case domain.PlatformTikTok:
		common.textPaths = append(common.textPaths,
			"comment_content", "comment.content", "comment.text",
		)
		common.messageIDPaths = append(common.messageIDPaths,
			"comment_id", "comment.cid", "comment.comment_id",
		)
		common.userIDPaths = append(common.userIDPaths,
			"open_id", "union_id", "user.open_id", "user.union_id",
		)
		common.usernamePaths = append(common.usernamePaths,
			"user.unique_id", "user.sec_uid",
		)
		common.receivedAtPaths = append(common.receivedAtPaths,
			"event_time", "create_time", "createTime",
		)
	case domain.PlatformFacebook, domain.PlatformInstagram:
		common.textPaths = append(common.textPaths,
			"messaging.0.message.text", "entry.0.messaging.0.message.text",
			"changes.0.value.message", "entry.0.changes.0.value.message", "value.message",
		)
		common.messageIDPaths = append(common.messageIDPaths,
			"messaging.0.message.mid", "entry.0.messaging.0.message.mid",
			"changes.0.value.comment_id", "entry.0.changes.0.value.comment_id", "value.comment_id",
		)
		common.userIDPaths = append(common.userIDPaths,
			"messaging.0.sender.id", "entry.0.messaging.0.sender.id",
			"changes.0.value.from.id", "entry.0.changes.0.value.from.id", "value.from.id",
		)
		common.displayPaths = append(common.displayPaths,
			"changes.0.value.from.name", "entry.0.changes.0.value.from.name", "value.from.name",
		)
		common.receivedAtPaths = append(common.receivedAtPaths,
			"messaging.0.timestamp", "entry.0.messaging.0.timestamp",
		)
	case domain.PlatformYouTube:
		common.textPaths = append(common.textPaths,
			"snippet.textMessageDetails.messageText", "textMessageDetails.messageText",
			"liveChatMessage.snippet.textMessageDetails.messageText",
		)
		common.messageIDPaths = append(common.messageIDPaths,
			"liveChatMessage.id", "snippet.id",
		)
		common.userIDPaths = append(common.userIDPaths,
			"authorDetails.channelId", "author.channelId", "liveChatMessage.authorDetails.channelId",
		)
		common.displayPaths = append(common.displayPaths,
			"authorDetails.displayName", "author.displayName", "liveChatMessage.authorDetails.displayName",
		)
		common.avatarPaths = append(common.avatarPaths,
			"authorDetails.profileImageUrl", "author.profileImageUrl",
		)
		common.receivedAtPaths = append(common.receivedAtPaths,
			"snippet.publishedAt", "publishedAt", "liveChatMessage.snippet.publishedAt",
		)
	case domain.PlatformTwitch, domain.PlatformKick:
		common.textPaths = append(common.textPaths, "event.message.text", "event.message.fragments.0.text", "data.message.text")
		common.messageIDPaths = append(common.messageIDPaths, "event.message_id", "event.id", "data.message_id")
		common.userIDPaths = append(common.userIDPaths, "event.chatter_user_id", "event.user_id", "data.user_id")
		common.usernamePaths = append(common.usernamePaths, "event.chatter_user_login", "event.user_login", "data.username")
		common.displayPaths = append(common.displayPaths, "event.chatter_user_name", "event.user_name", "data.display_name")
		common.receivedAtPaths = append(common.receivedAtPaths, "event.created_at", "subscription.created_at")
	case domain.PlatformShopee, domain.PlatformLazada:
		common.textPaths = append(common.textPaths, "data.comment", "data.message", "live.comment", "payload.data.comment")
		common.messageIDPaths = append(common.messageIDPaths, "data.comment_id", "data.message_id", "live.comment_id")
		common.userIDPaths = append(common.userIDPaths, "data.buyer_id", "data.user_id", "buyer.id")
		common.usernamePaths = append(common.usernamePaths, "data.buyer_username", "data.username", "buyer.username")
		common.orderIDPaths = append(common.orderIDPaths, "data.order_sn", "data.order_id", "order_sn")
		common.receivedAtPaths = append(common.receivedAtPaths, "data.update_time", "data.create_time")
	case domain.PlatformZalo:
		common.textPaths = append(common.textPaths, "message.text", "event.message.text", "data.message")
		common.messageIDPaths = append(common.messageIDPaths, "message.msg_id", "event.message.msg_id")
		common.userIDPaths = append(common.userIDPaths, "sender.id", "user_id_by_app", "event.sender.id")
		common.displayPaths = append(common.displayPaths, "sender.display_name", "event.sender.display_name")
		common.receivedAtPaths = append(common.receivedAtPaths, "event.timestamp", "message.timestamp")
	case domain.PlatformX, domain.PlatformLinkedIn:
		common.textPaths = append(common.textPaths, "data.text", "event.text", "activity.message")
		common.messageIDPaths = append(common.messageIDPaths, "data.id", "event.id", "activity.id")
		common.userIDPaths = append(common.userIDPaths, "data.author_id", "event.author_id", "actor.id")
		common.usernamePaths = append(common.usernamePaths, "includes.users.0.username", "actor.name")
	}
	return common
}

func adapterPayloadItems(payload map[string]any) []map[string]any {
	arrayPaths := []string{
		"events", "messages", "comments", "items",
		"payload.events", "payload.messages", "payload.comments",
		"data.events", "data.messages", "data.items",
		"entry", "entry.0.messaging", "entry.0.changes",
		"messaging", "changes",
	}
	for _, path := range arrayPaths {
		value, ok := lookupAnyPath(payload, path)
		if !ok {
			continue
		}
		items := mapsFromSlice(value)
		if len(items) > 0 {
			return items
		}
	}
	return []map[string]any{payload}
}

func mapsFromSlice(value any) []map[string]any {
	rawItems, ok := value.([]any)
	if !ok {
		return nil
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, item := range rawItems {
		if mapped, ok := item.(map[string]any); ok {
			items = append(items, mapped)
		}
	}
	return items
}

func normalizeLivestreamEventType(raw string, text string, payload map[string]any) string {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	normalized = strings.ReplaceAll(normalized, " ", "_")

	switch {
	case strings.Contains(normalized, "gift"):
		return domain.LivestreamEventGift
	case strings.Contains(normalized, "like") || strings.Contains(normalized, "reaction"):
		return domain.LivestreamEventLike
	case strings.Contains(normalized, "follow") || strings.Contains(normalized, "subscribe"):
		return domain.LivestreamEventFollow
	case strings.Contains(normalized, "share"):
		return domain.LivestreamEventShare
	case strings.Contains(normalized, "question") || strings.Contains(text, "?"):
		return domain.LivestreamEventQuestion
	case strings.Contains(normalized, "purchase") || strings.Contains(normalized, "buy") || strings.Contains(normalized, "checkout"):
		return domain.LivestreamEventPurchaseIntent
	case strings.Contains(normalized, "product") || strings.Contains(normalized, "sku"):
		return domain.LivestreamEventProductInterest
	case strings.Contains(normalized, "moderation") || strings.Contains(normalized, "flag"):
		return domain.LivestreamEventModerationFlag
	case strings.Contains(normalized, "stream") || strings.Contains(normalized, "live_status"):
		return domain.LivestreamEventStreamStatus
	case strings.Contains(normalized, "comment") || strings.Contains(normalized, "message") || strings.Contains(normalized, "chat"):
		return domain.LivestreamEventChatMessage
	}

	if lookupString(payload, pathVariants([]string{"gift_id", "gift.id", "gift_name", "gift.name"})...) != "" {
		return domain.LivestreamEventGift
	}
	if lookupInt(payload, pathVariants([]string{"like_count", "likes"})...) > 0 {
		return domain.LivestreamEventLike
	}
	if text != "" {
		return domain.LivestreamEventChatMessage
	}
	return domain.LivestreamEventUnknown
}

func messageTypeForLivestreamEvent(eventType string) string {
	switch eventType {
	case domain.LivestreamEventQuestion:
		return "question"
	case domain.LivestreamEventProductInterest, domain.LivestreamEventPurchaseIntent:
		return "commerce_intent"
	case domain.LivestreamEventGift, domain.LivestreamEventLike, domain.LivestreamEventFollow, domain.LivestreamEventShare:
		return "engagement"
	case domain.LivestreamEventModerationFlag:
		return "moderation"
	default:
		return "chat"
	}
}

func extractProductRefs(payload map[string]any) []domain.CanonicalProductRef {
	refs := make([]domain.CanonicalProductRef, 0)
	addRef := func(ref domain.CanonicalProductRef) {
		ref.ProductID = strings.TrimSpace(ref.ProductID)
		ref.SKU = strings.TrimSpace(ref.SKU)
		ref.ExternalProductID = strings.TrimSpace(ref.ExternalProductID)
		ref.VariantID = strings.TrimSpace(ref.VariantID)
		if ref.ProductID == "" && ref.SKU == "" && ref.ExternalProductID == "" && ref.VariantID == "" {
			return
		}
		for _, existing := range refs {
			if existing.ProductID == ref.ProductID && existing.SKU == ref.SKU && existing.ExternalProductID == ref.ExternalProductID && existing.VariantID == ref.VariantID {
				return
			}
		}
		refs = append(refs, ref)
	}

	addRef(domain.CanonicalProductRef{
		ProductID:         lookupString(payload, pathVariants([]string{"product_id", "product.id", "product.product_id", "shop_product_id"})...),
		SKU:               lookupString(payload, pathVariants([]string{"sku", "product.sku", "product.seller_sku"})...),
		ExternalProductID: lookupString(payload, pathVariants([]string{"external_product_id", "product.external_id", "platform_product_id"})...),
		VariantID:         lookupString(payload, pathVariants([]string{"variant_id", "product.variant_id", "sku_id"})...),
	})

	productIDs := lookupStringSlice(payload, pathVariants([]string{"product_ids", "productIds"})...)
	for _, productID := range productIDs {
		addRef(domain.CanonicalProductRef{ProductID: productID})
	}

	for _, path := range pathVariants([]string{"products", "product_refs", "items", "cart.items"}) {
		value, ok := lookupAnyPath(payload, path)
		if !ok {
			continue
		}
		for _, item := range mapsFromSlice(value) {
			addRef(domain.CanonicalProductRef{
				ProductID:         lookupString(item, "product_id", "id", "product.id"),
				SKU:               lookupString(item, "sku", "seller_sku"),
				ExternalProductID: lookupString(item, "external_product_id", "external_id", "platform_product_id"),
				VariantID:         lookupString(item, "variant_id", "sku_id"),
			})
		}
	}
	return refs
}
