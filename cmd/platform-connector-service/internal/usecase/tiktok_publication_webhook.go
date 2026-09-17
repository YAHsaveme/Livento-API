package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"strconv"
	"strings"
	"time"
)

func isTikTokPublicationEvent(event domain.WebhookEventRecord) bool {
	if event.Platform != domain.PlatformTikTok {
		return false
	}
	switch event.EventType {
	case tiktok.EventPostPublishComplete, tiktok.EventPostPublishFailed, tiktok.EventPostPublishInboxDelivered, tiktok.EventPostPublishPubliclyAvailable, tiktok.EventPostPublishNoLongerPubliclyAvailable:
		return true
	}
	return false
}

func (p webhookProcessor) parseTikTokPublicationWebhook(payload tiktok.WebhookPayload) (domain.TikTokPublicationWebhook, error) {
	event := domain.TikTokPublicationWebhook{Event: payload.Event, ExternalAccountID: payload.UserOpenID, CreatedAt: time.Unix(payload.CreateTime, 0)}
	if strings.TrimSpace(payload.UserOpenID) == "" || payload.CreateTime <= 0 || event.CreatedAt.After(p.clock.Now().Add(5*time.Minute)) {
		return event, fmt.Errorf("%w: invalid publication webhook identity or time", domain.ErrValidation)
	}
	var content struct {
		PublishID string          `json:"publish_id"`
		PostID    json.RawMessage `json:"post_id"`
		Reason    string          `json:"reason"`
	}
	if err := json.Unmarshal([]byte(payload.Content), &content); err != nil {
		return event, fmt.Errorf("%w: invalid publication webhook content", domain.ErrValidation)
	}
	event.PublishID, event.Reason = strings.TrimSpace(content.PublishID), content.Reason
	if event.PublishID == "" || len(event.PublishID) > 256 || len(event.Reason) > 512 {
		return event, fmt.Errorf("%w: invalid publication receipt or reason", domain.ErrValidation)
	}
	if payload.Event == tiktok.EventPostPublishPubliclyAvailable || payload.Event == tiktok.EventPostPublishNoLongerPubliclyAvailable {
		raw := string(content.PostID)
		if len(raw) > 0 && raw[0] == '"' {
			if err := json.Unmarshal(content.PostID, &raw); err != nil {
				return event, domain.ErrValidation
			}
		}
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil || n == 0 {
			return event, fmt.Errorf("%w: invalid publication post ID", domain.ErrValidation)
		}
		event.PostID = strconv.FormatUint(n, 10)
	}
	return event, nil
}

func (p webhookProcessor) resolveTikTokPublicationOwner(ctx context.Context, payload tiktok.WebhookPayload) (*domain.TikTokPublication, error) {
	event, err := p.parseTikTokPublicationWebhook(payload)
	if err != nil {
		return nil, err
	}
	return p.repo.GetTikTokPublicationByAccountPublishID(ctx, event.ExternalAccountID, event.PublishID)
}

func (p webhookProcessor) applyTikTokPublicationWebhook(ctx context.Context, payload tiktok.WebhookPayload) error {
	event, err := p.parseTikTokPublicationWebhook(payload)
	if err != nil {
		return err
	}
	return p.repo.ApplyTikTokPublicationWebhook(ctx, event)
}
