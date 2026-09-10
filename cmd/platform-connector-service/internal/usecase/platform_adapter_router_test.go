package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestCanonicalEventToChatRequestPreservesPlatformBinding(t *testing.T) {
	req := canonicalEventToChatRequest(domain.CanonicalLivestreamEvent{
		EventID:              "event-1",
		TenantID:             "tenant-1",
		SessionID:            "session-1",
		Platform:             "youtube",
		PlatformConnectionID: "connection-1",
		PlatformAccountID:    "channel-1",
		Message: domain.CanonicalLivestreamMessage{
			ID:   "comment-1",
			Text: "Xin chào",
		},
		ReceivedAt: time.Date(2026, 8, 23, 8, 0, 0, 0, time.UTC),
	})
	if req.PlatformConnectionID != "connection-1" || req.PlatformAccountID != "channel-1" {
		t.Fatalf("platform binding = %q/%q", req.PlatformConnectionID, req.PlatformAccountID)
	}
}

type adapterFixedClock struct {
	now time.Time
}

func (c adapterFixedClock) Now() time.Time {
	return c.now
}

func newTestPlatformAdapterRouter(publisher *fakePublisher) *PlatformAdapterRouter {
	ingestion := NewIngestionUsecase(&fakeDeduper{}, publisher, time.Hour, time.Hour)
	ingestion.publishBackoffs = nil
	return NewPlatformAdapterRouter(ingestion, nil, adapterFixedClock{
		now: time.Date(2026, 7, 10, 10, 0, 0, 0, time.UTC),
	})
}

func TestPlatformAdapterRouterRoutesTikTokCommentToAI(t *testing.T) {
	publisher := &fakePublisher{}
	router := newTestPlatformAdapterRouter(publisher)

	result, err := router.RouteLivestreamEvent(context.Background(), domain.PlatformLivestreamRouteRequest{
		TenantID:  "tenant-1",
		SessionID: "session-1",
		Platform:  "tiktok",
		Payload: map[string]any{
			"event_type": "comment",
			"comment_id": "comment-1",
			"comment":    "  Size   M con hang khong  ",
			"user": map[string]any{
				"open_id":    "tt-user-1",
				"nickname":   "Huy",
				"is_vip":     true,
				"avatar_url": "https://cdn.example/avatar.png",
			},
			"product_id": "prod-1",
			"sku":        "SKU-M",
		},
	})
	if err != nil {
		t.Fatalf("RouteLivestreamEvent() error = %v", err)
	}
	if result.Status != "accepted" || result.Routed != 1 || result.Duplicates != 0 {
		t.Fatalf("result = %#v, want one accepted route", result)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(publisher.events))
	}

	payload, ok := publisher.events[0].event.Payload.(domain.NormalizedChatMessage)
	if !ok {
		t.Fatalf("payload type = %T, want NormalizedChatMessage", publisher.events[0].event.Payload)
	}
	if payload.Platform != domain.PlatformTikTok || payload.UserID != "tt-user-1" || payload.UserName != "Huy" {
		t.Fatalf("payload platform/user = %q/%q/%q", payload.Platform, payload.UserID, payload.UserName)
	}
	if payload.NormalizedText != "Size M con hang khong" {
		t.Fatalf("normalized text = %q", payload.NormalizedText)
	}
	if payload.Metadata["platform_event_type"] != domain.LivestreamEventChatMessage {
		t.Fatalf("platform_event_type = %#v, want chat_message", payload.Metadata["platform_event_type"])
	}
	if payload.Metadata["product_id"] != "prod-1" {
		t.Fatalf("product_id metadata = %#v, want prod-1", payload.Metadata["product_id"])
	}
	if payload.Metadata["viewer_is_vip"] != true {
		t.Fatalf("viewer_is_vip metadata = %#v, want true", payload.Metadata["viewer_is_vip"])
	}
}

func TestPlatformAdapterRouterRoutesFacebookMessengerWebhook(t *testing.T) {
	publisher := &fakePublisher{}
	router := newTestPlatformAdapterRouter(publisher)

	result, err := router.RouteLivestreamEvent(context.Background(), domain.PlatformLivestreamRouteRequest{
		TenantID:  "tenant-1",
		SessionID: "session-1",
		Platform:  "facebook",
		Payload: map[string]any{
			"entry": []any{
				map[string]any{
					"messaging": []any{
						map[string]any{
							"sender": map[string]any{"id": "fb-user-1"},
							"message": map[string]any{
								"mid":  "m-1",
								"text": "Gia bao nhieu?",
							},
							"timestamp": float64(1783677600000),
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("RouteLivestreamEvent() error = %v", err)
	}
	if result.Routed != 1 {
		t.Fatalf("routed = %d, want 1", result.Routed)
	}

	payload := publisher.events[0].event.Payload.(domain.NormalizedChatMessage)
	if payload.Platform != domain.PlatformFacebook || payload.UserID != "fb-user-1" {
		t.Fatalf("payload platform/user = %q/%q", payload.Platform, payload.UserID)
	}
	if payload.Message != "Gia bao nhieu?" {
		t.Fatalf("message = %q", payload.Message)
	}
	if payload.Metadata["platform_event_type"] != domain.LivestreamEventQuestion {
		t.Fatalf("platform_event_type = %#v, want question", payload.Metadata["platform_event_type"])
	}
}

func TestPlatformAdapterRouterSynthesizesGiftText(t *testing.T) {
	publisher := &fakePublisher{}
	router := newTestPlatformAdapterRouter(publisher)

	result, err := router.RouteLivestreamEvent(context.Background(), domain.PlatformLivestreamRouteRequest{
		TenantID:  "tenant-1",
		SessionID: "session-1",
		Platform:  "tiktok",
		Payload: map[string]any{
			"event_type": "gift",
			"event_id":   "gift-event-1",
			"user":       map[string]any{"open_id": "tt-user-2", "nickname": "Mai"},
			"gift":       map[string]any{"id": "rose", "name": "Rose", "value": float64(15)},
		},
	})
	if err != nil {
		t.Fatalf("RouteLivestreamEvent() error = %v", err)
	}
	if result.Routed != 1 {
		t.Fatalf("routed = %d, want 1", result.Routed)
	}

	payload := publisher.events[0].event.Payload.(domain.NormalizedChatMessage)
	if payload.Message != "Sent gift Rose worth 15" {
		t.Fatalf("message = %q, want synthesized gift text", payload.Message)
	}
	if payload.Metadata["gift_name"] != "Rose" || payload.Metadata["gift_value"] != 15 {
		t.Fatalf("gift metadata = %#v/%#v", payload.Metadata["gift_name"], payload.Metadata["gift_value"])
	}
	if payload.Metadata["message_type"] != "engagement" {
		t.Fatalf("message_type = %#v, want engagement", payload.Metadata["message_type"])
	}
}

func TestPlatformAdapterRouterRejectsUnsupportedPlatform(t *testing.T) {
	router := newTestPlatformAdapterRouter(&fakePublisher{})

	_, err := router.RouteLivestreamEvent(context.Background(), domain.PlatformLivestreamRouteRequest{
		TenantID:  "tenant-1",
		SessionID: "session-1",
		Platform:  "unsupported-network",
		Payload:   map[string]any{"message": "hello"},
	})
	if !errors.Is(err, domain.ErrUnsupportedPlatform) {
		t.Fatalf("error = %v, want ErrUnsupportedPlatform", err)
	}
}

func TestPlatformAdapterRouterSupportsExtendedPlatforms(t *testing.T) {
	tests := []struct {
		platform string
		payload  map[string]any
	}{
		{domain.PlatformInstagram, map[string]any{"comment": "Instagram co freeship khong?", "from": map[string]any{"id": "ig-1", "name": "An"}}},
		{domain.PlatformTwitch, map[string]any{"event": map[string]any{"message_id": "tw-1", "chatter_user_id": "tw-user", "chatter_user_name": "Binh", "message": map[string]any{"text": "Twitch hello"}}}},
		{domain.PlatformShopee, map[string]any{"data": map[string]any{"comment_id": "sp-1", "buyer_id": "buyer-1", "buyer_username": "Chi", "comment": "Shopee size M con khong?"}}},
		{domain.PlatformLazada, map[string]any{"data": map[string]any{"comment_id": "lz-1", "user_id": "buyer-2", "username": "Dung", "comment": "Lazada giao khi nao?"}}},
		{domain.PlatformZalo, map[string]any{"message": map[string]any{"msg_id": "za-1", "text": "Zalo xin tu van"}, "sender": map[string]any{"id": "za-user"}}},
		{domain.PlatformX, map[string]any{"data": map[string]any{"id": "x-1", "author_id": "x-user", "text": "X live question?"}}},
		{domain.PlatformLinkedIn, map[string]any{"activity": map[string]any{"id": "li-1", "message": "LinkedIn live hello"}, "actor": map[string]any{"id": "li-user"}}},
		{domain.PlatformKick, map[string]any{"event": map[string]any{"message_id": "kick-1", "user_id": "kick-user", "user_name": "Huy", "message": map[string]any{"text": "Kick hello"}}}},
	}

	for _, test := range tests {
		t.Run(test.platform, func(t *testing.T) {
			publisher := &fakePublisher{}
			router := newTestPlatformAdapterRouter(publisher)
			result, err := router.RouteLivestreamEvent(context.Background(), domain.PlatformLivestreamRouteRequest{
				TenantID: "tenant-1", SessionID: "session-1", Platform: test.platform, Payload: test.payload,
			})
			if err != nil {
				t.Fatalf("RouteLivestreamEvent() error = %v", err)
			}
			if result.Routed != 1 || len(publisher.events) != 1 {
				t.Fatalf("result = %+v, published = %d", result, len(publisher.events))
			}
			message := publisher.events[0].event.Payload.(domain.NormalizedChatMessage)
			if message.Platform != test.platform || message.NormalizedText == "" {
				t.Fatalf("message = %+v", message)
			}
		})
	}
}
