package usecase

import (
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestTwitchWebhookReadinessRequiresAutomaticManagerAndHTTPSCallback(t *testing.T) {
	t.Setenv("TWITCH_EVENTSUB_SECRET", "eventsub-secret")
	t.Setenv("PUBLIC_BASE_URL", "https://api.livento.me")
	t.Setenv("TWITCH_EVENTSUB_CALLBACK_URL", "")
	t.Setenv("TWITCH_EVENTSUB_MANAGER_ENABLED", "false")
	if LoadPlatformRuntimeConfig()[domain.PlatformTwitch].WebhookConfigured {
		t.Fatal("Twitch webhook must not be reported ready while the exact-binding manager is disabled")
	}
	t.Setenv("TWITCH_EVENTSUB_MANAGER_ENABLED", "true")
	if !LoadPlatformRuntimeConfig()[domain.PlatformTwitch].WebhookConfigured {
		t.Fatal("Twitch webhook should be ready with manager, secret, and HTTPS callback")
	}
	t.Setenv("TWITCH_EVENTSUB_CALLBACK_URL", "http://api.livento.me/api/v1/webhook/twitch")
	if LoadPlatformRuntimeConfig()[domain.PlatformTwitch].WebhookConfigured {
		t.Fatal("Twitch webhook must fail closed for a non-HTTPS callback")
	}
}
