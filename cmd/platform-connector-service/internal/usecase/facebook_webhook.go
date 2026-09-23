package usecase

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/platformwebhooks"
)

func (p webhookProcessor) processFacebook(ctx context.Context, rawMap map[string]any) error {
	// Validate the whole batch before the first durable write. A retry after a
	// later database failure skips already processed subevents independently.
	notifications, err := platformwebhooks.SplitFacebookNotifications(rawMap)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	for _, notification := range notifications {
		encoded, err := json.Marshal(notification.Payload)
		if err != nil {
			return fmt.Errorf("encode Facebook notification: %w", err)
		}
		eventType := notification.EventType()
		event := domain.WebhookEventRecord{
			Platform: domain.PlatformFacebook,
			// Canonical JSON makes whitespace, property order and rebatching
			// irrelevant. Event time/content still distinguish real changes.
			DedupeKey: stableWebhookDedupeKey(domain.PlatformFacebook, eventType, encoded),
			EventType: eventType, Payload: notification.Payload,
		}
		if notification.Object == "page" {
			// A User/App object with the same ID must never inherit Page ownership.
			event.UserOpenID = notification.EntryID
		}
		if err := p.processDurableWebhook(ctx, event, func(context.Context) error {
			p.logger.Info("Facebook webhook retained without a projection", "event", eventType)
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
