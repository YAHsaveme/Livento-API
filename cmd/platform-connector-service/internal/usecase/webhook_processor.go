package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/platformwebhooks"
	"github.com/livento/livento/pkg/tiktok"
)

const (
	webhookProcessingLease        = 30 * time.Second
	webhookProcessingStateTimeout = 2 * time.Second
)

type webhookProcessor struct {
	repo      domain.PlatformRepository
	bindings  domain.LiveCommentBindingRepository
	ingestion ChatMessageIngestor
	clock     Clock
	logger    *slog.Logger
}

func newWebhookProcessor(
	repo domain.PlatformRepository,
	bindings domain.LiveCommentBindingRepository,
	ingestion ChatMessageIngestor,
	clock Clock,
	logger *slog.Logger,
) webhookProcessor {
	if clock == nil {
		clock = realClock{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return webhookProcessor{repo: repo, bindings: bindings, ingestion: ingestion, clock: clock, logger: logger}
}

func (p webhookProcessor) processTikTok(ctx context.Context, payload tiktok.WebhookPayload) error {
	if strings.TrimSpace(payload.Event) == "" {
		return fmt.Errorf("%w: TikTok event is required", domain.ErrValidation)
	}

	event := domain.WebhookEventRecord{
		Platform:   domain.PlatformTikTok,
		DedupeKey:  p.tiktokDedupeKey(payload),
		EventType:  payload.Event,
		UserOpenID: payload.UserOpenID,
		Payload: map[string]any{
			"client_key":     payload.ClientKey,
			"create_time":    payload.CreateTime,
			"content":        payload.Content,
			"parsed_content": parseJSONStringMap(payload.Content),
		},
	}
	return p.processDurableWebhook(ctx, event, func(actionCtx context.Context) error {
		return p.applyTikTokWebhook(actionCtx, payload)
	})
}

func (p webhookProcessor) applyTikTokWebhook(ctx context.Context, payload tiktok.WebhookPayload) error {
	switch payload.Event {
	case tiktok.EventAuthorizationRemoved:
		return p.handleTikTokAuthorizationRemoved(ctx, payload)
	case tiktok.EventPostPublishComplete, tiktok.EventPostPublishFailed, tiktok.EventPostPublishInboxDelivered, tiktok.EventPostPublishPubliclyAvailable, tiktok.EventPostPublishNoLongerPubliclyAvailable:
		return p.applyTikTokPublicationWebhook(ctx, payload)
	case tiktok.EventOrderRedeemSuccess, tiktok.EventOrderRefundSuccess, tiktok.EventOrderRefundTraceback:
		return p.applyTikTokOrderWebhook(ctx, payload)
	case tiktok.EventOrderRefundFail:
		p.logger.Warn("TikTok refund webhook reported failure", "event", payload.Event)
	default:
		p.logger.Info("unhandled TikTok webhook event retained without a projection", "event", payload.Event)
	}
	return nil
}

func (p webhookProcessor) processFacebook(ctx context.Context, payload *platformwebhooks.FacebookPayload, rawMap map[string]any, rawBody []byte) error {
	eventType := platformwebhooks.FacebookEventType(payload)
	externalAccountID := platformwebhooks.FacebookExternalAccountID(payload)

	event := domain.WebhookEventRecord{
		Platform:   domain.PlatformFacebook,
		DedupeKey:  stableWebhookDedupeKey(domain.PlatformFacebook, eventType, rawBody),
		EventType:  eventType,
		UserOpenID: externalAccountID,
		Payload:    rawMap,
	}
	return p.processDurableWebhook(ctx, event, func(context.Context) error {
		p.logger.Info("Facebook webhook accepted", "event", eventType)
		return nil
	})
}

func (p webhookProcessor) processYouTube(ctx context.Context, feed *platformwebhooks.YouTubeFeed, rawBody []byte) error {
	eventType := platformwebhooks.YouTubeEventType(feed)
	externalAccountID := platformwebhooks.YouTubeExternalAccountID(feed)

	event := domain.WebhookEventRecord{
		Platform:   domain.PlatformYouTube,
		DedupeKey:  stableWebhookDedupeKey(domain.PlatformYouTube, eventType, rawBody),
		EventType:  eventType,
		UserOpenID: externalAccountID,
		Payload:    youtubePayloadMap(feed),
	}
	return p.processDurableWebhook(ctx, event, func(context.Context) error {
		p.logger.Info("YouTube webhook accepted", "event", eventType)
		return nil
	})
}

func (p webhookProcessor) processTwitch(
	ctx context.Context,
	envelope *platformwebhooks.TwitchEventSubEnvelope,
	rawMap map[string]any,
	messageID,
	messageType string,
) error {
	eventType := platformwebhooks.TwitchEventType(envelope)
	externalAccountID := platformwebhooks.TwitchExternalAccountID(envelope)
	dedupeKey := strings.TrimSpace(messageID)
	if dedupeKey == "" {
		dedupeKey = stableWebhookDedupeKey(domain.PlatformTwitch, eventType, mustJSON(rawMap))
	}
	rawMap["message_type"] = messageType
	event := domain.WebhookEventRecord{
		Platform:               domain.PlatformTwitch,
		DedupeKey:              dedupeKey,
		EventType:              eventType,
		UserOpenID:             externalAccountID,
		ProviderSubscriptionID: strings.TrimSpace(envelope.Subscription.ID),
		Payload:                rawMap,
	}

	if messageType == platformwebhooks.TwitchMessageTypeRevocation {
		return p.processDurableWebhook(ctx, event, func(actionCtx context.Context) error {
			if p.bindings == nil || strings.TrimSpace(event.ProviderSubscriptionID) == "" {
				return domain.ErrProviderSubscriptionNotFound
			}
			return p.bindings.MarkProviderSubscriptionRevoked(
				actionCtx,
				domain.PlatformTwitch,
				event.ProviderSubscriptionID,
				envelope.Subscription.Type,
				envelope.Subscription.Status,
				p.clock.Now(),
			)
		})
	}

	if strings.TrimSpace(envelope.Subscription.Type) != twitchChatMessageSubscriptionType {
		return p.processDurableWebhook(ctx, event, func(context.Context) error {
			p.logger.Info("Twitch EventSub message accepted", "event", eventType)
			return nil
		})
	}
	if p.bindings == nil || p.ingestion == nil || strings.TrimSpace(event.ProviderSubscriptionID) == "" {
		return domain.ErrProviderSubscriptionNotFound
	}
	binding, err := p.bindings.ResolveProviderCommentBinding(
		ctx,
		domain.PlatformTwitch,
		event.ProviderSubscriptionID,
		envelope.Subscription.Type,
		externalAccountID,
		p.clock.Now(),
	)
	if err != nil {
		return err
	}
	event.TenantID = binding.TenantID
	event.PlatformConnectionID = binding.PlatformConnectionID
	return p.processDurableWebhook(ctx, event, func(actionCtx context.Context) error {
		message, err := platformwebhooks.ParseTwitchChatMessage(envelope)
		if err != nil {
			return fmt.Errorf("%w: %v", domain.ErrValidation, err)
		}
		_, err = p.ingestion.IngestChatMessage(actionCtx, twitchChatRequest(binding, event, message, p.clock.Now()))
		return err
	})
}

func (p webhookProcessor) processDurableWebhook(
	ctx context.Context,
	event domain.WebhookEventRecord,
	action func(context.Context) error,
) error {
	if isTikTokPublicationEvent(event) {
		publication, err := p.resolveTikTokPublicationOwner(ctx, tikTokPayloadFromEvent(event))
		if err == nil {
			event.TenantID, event.PlatformConnectionID = publication.TenantID, publication.ConnectionID
		} else if !errors.Is(err, domain.ErrPublicationNotFound) && !errors.Is(err, domain.ErrValidation) {
			return err
		}
	} else if isTikTokOrderEvent(event) {
		// Minis sends an empty user_openid in documented callbacks. Resolve the
		// tenant from the prepayment mapping, never from a creator's OAuth account.
		order, err := p.resolveTikTokWebhookOrder(ctx, tikTokPayloadFromEvent(event))
		if err == nil {
			event.TenantID, event.PlatformConnectionID = order.TenantID, order.ConnectionID
		} else if !errors.Is(err, domain.ErrOrderNotFound) && !errors.Is(err, domain.ErrValidation) {
			return err
		}
	} else if externalAccountID := strings.TrimSpace(event.UserOpenID); externalAccountID != "" && strings.TrimSpace(event.TenantID) == "" {
		owner, err := p.repo.ResolveWebhookEventOwnership(ctx, event.Platform, externalAccountID)
		switch {
		case err == nil && owner != nil:
			event.TenantID = owner.TenantID
			event.PlatformConnectionID = owner.PlatformConnectionID
		case errors.Is(err, domain.ErrConnectionNotFound):
			p.logger.Info("webhook ownership is not connected", "platform", event.Platform, "event", event.EventType)
		case errors.Is(err, domain.ErrConnectionAmbiguous):
			p.logger.Warn("webhook ownership is ambiguous and remains unowned", "platform", event.Platform, "event", event.EventType)
		case err != nil:
			return fmt.Errorf("resolve webhook ownership: %w", err)
		}
	}

	now := p.clock.Now().UTC()
	claim, err := p.repo.ClaimWebhookEvent(ctx, event, now, now.Add(webhookProcessingLease))
	if errors.Is(err, domain.ErrWebhookDuplicate) {
		p.logger.Info("duplicate processed webhook skipped", "platform", event.Platform, "event", event.EventType)
		return nil
	}
	if err != nil {
		return err
	}
	if claim == nil {
		return errors.New("webhook repository returned an empty processing claim")
	}

	return p.completeWebhookClaim(ctx, event, *claim, action)
}

func (p webhookProcessor) completeWebhookClaim(ctx context.Context, event domain.WebhookEventRecord, claim domain.WebhookEventClaim, action func(context.Context) error) error {
	actionCtx, cancelAction := context.WithTimeout(ctx, 20*time.Second)
	defer cancelAction()
	if err := action(actionCtx); err != nil {
		stateCtx, cancelState := context.WithTimeout(context.WithoutCancel(ctx), webhookProcessingStateTimeout)
		markErr := p.repo.MarkWebhookEventFailed(stateCtx, claim.EventID, claim.ClaimToken, err.Error(), p.clock.Now())
		cancelState()
		if markErr != nil {
			return errors.Join(err, fmt.Errorf("mark webhook processing failed: %w", markErr))
		}
		return err
	}

	stateCtx, cancelState := context.WithTimeout(context.WithoutCancel(ctx), webhookProcessingStateTimeout)
	err := p.repo.MarkWebhookEventProcessed(stateCtx, claim.EventID, claim.ClaimToken, p.clock.Now())
	cancelState()
	if err != nil {
		return fmt.Errorf("mark webhook processed: %w", err)
	}
	p.logger.Info("webhook processing completed",
		"platform", event.Platform,
		"event", event.EventType,
		"attempt", claim.Attempt,
	)
	return nil
}

func twitchChatRequest(
	binding *domain.LiveCommentBinding,
	event domain.WebhookEventRecord,
	message *platformwebhooks.TwitchChatMessage,
	receivedAt time.Time,
) domain.ChatMessageRequest {
	return domain.ChatMessageRequest{
		EventID:              message.MessageID,
		RequestID:            "twitch-" + message.MessageID,
		CorrelationID:        binding.SessionID,
		IdempotencyKey:       "twitch:" + event.ProviderSubscriptionID + ":" + message.MessageID,
		TenantID:             binding.TenantID,
		SessionID:            binding.SessionID,
		Platform:             domain.PlatformTwitch,
		PlatformConnectionID: binding.PlatformConnectionID,
		PlatformAccountID:    binding.ExternalAccountID,
		PlatformMessageID:    message.MessageID,
		Message:              message.Text,
		UserID:               message.ChatterUserID,
		UserName:             firstNonEmpty(message.ChatterUserName, message.ChatterUserLogin),
		Timestamp:            receivedAt.UTC().Format(time.RFC3339Nano),
		Metadata: map[string]any{
			"source":                   "twitch_eventsub",
			"provider_subscription_id": event.ProviderSubscriptionID,
			"message_type":             message.MessageType,
			"color":                    message.Color,
			"badges":                   message.Badges,
		},
	}
}

func (p webhookProcessor) handleTikTokAuthorizationRemoved(ctx context.Context, payload tiktok.WebhookPayload) error {
	if strings.TrimSpace(payload.UserOpenID) == "" || payload.CreateTime <= 0 {
		return fmt.Errorf("%w: TikTok authorization removal identity or time is missing", domain.ErrValidation)
	}
	// Revocation concerns this app/user authorization, including connections in
	// several workspaces. No token decryption is needed to remove credentials.
	// The repository compares the event time atomically with the latest grant.
	return p.repo.RevokeTikTokAuthorization(ctx, payload.UserOpenID, time.Unix(payload.CreateTime, 0))
}

func (p webhookProcessor) tiktokDedupeKey(payload tiktok.WebhookPayload) string {
	return fmt.Sprintf("%s:%s:%d:%s",
		payload.Event,
		payload.UserOpenID,
		payload.CreateTime,
		shortSHA256([]byte(payload.Content)),
	)
}

func stableWebhookDedupeKey(platform string, eventType string, rawBody []byte) string {
	return platform + ":" + eventType + ":" + shortSHA256(rawBody)
}

func shortSHA256(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:24]
}

func parseJSONStringMap(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func mustJSON(value any) []byte {
	encoded, _ := json.Marshal(value)
	return encoded
}

func youtubePayloadMap(feed *platformwebhooks.YouTubeFeed) map[string]any {
	if feed == nil {
		return map[string]any{}
	}

	entries := make([]map[string]any, 0, len(feed.Entries))
	for _, entry := range feed.Entries {
		entries = append(entries, map[string]any{
			"id":         entry.ID,
			"video_id":   entry.VideoID,
			"channel_id": entry.ChannelID,
			"title":      entry.Title,
			"url":        entry.Link.Href,
			"author": map[string]any{
				"name": entry.Author.Name,
				"uri":  entry.Author.URI,
			},
			"published": entry.Published,
			"updated":   entry.Updated,
		})
	}

	return map[string]any{
		"title":   feed.Title,
		"topic":   platformwebhooks.YouTubeTopic(feed),
		"updated": feed.Updated,
		"entries": entries,
	}
}
