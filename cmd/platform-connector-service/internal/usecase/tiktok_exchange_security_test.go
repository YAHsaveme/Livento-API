package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

func TestTikTokExchangeRejectsUnprotectedStateBeforeProviderRequest(t *testing.T) {
	for _, secret := range []string{"", "too-short", strings.Repeat(" ", 32)} {
		t.Run("secret-"+string(rune('a'+len(secret))), func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("OAuth provider must not be contacted without state protection")
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer provider.Close()
			client := tiktok.NewClient("key", "secret")
			client.BaseURL = provider.URL
			client.ConfigureOAuth("https://livento.example/tiktok/oauth/callback", nil, "")
			service := NewTikTokUsecaseWithOptions(nil, client, nil, fixedClock{}, TikTokOptions{OAuthStateSecret: secret})
			result, err := service.ExchangeCode(context.Background(), "tenant-1", "actor-1", domain.ExchangeCodeRequest{Code: "code", State: "untrusted-state"})
			if result != nil || !errors.Is(err, domain.ErrTikTokNotConfigured) {
				t.Fatalf("ExchangeCode() = %v, %v; want no result and ErrTikTokNotConfigured", result, err)
			}
		})
	}
}

func TestTikTokExchangeRejectsMissingStateBeforeProviderRequest(t *testing.T) {
	client := tiktok.NewClient("key", "secret")
	client.ConfigureOAuth("https://livento.example/tiktok/oauth/callback", nil, "")
	service := NewTikTokUsecaseWithOptions(nil, client, nil, fixedClock{}, TikTokOptions{OAuthStateSecret: strings.Repeat("s", 32)})
	result, err := service.ExchangeCode(context.Background(), "tenant-1", "actor-1", domain.ExchangeCodeRequest{Code: "code"})
	if result != nil || !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ExchangeCode() = %v, %v; want no result and ErrValidation", result, err)
	}
}
