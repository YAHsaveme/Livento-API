package repository

import (
	"encoding/json"
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPostgresTikTokShopRefreshRetainsSellerBindingAndClearsRevokedGrants(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same seller", true: "different seller"}[changed], func(t *testing.T) {
			repo := isolatedTikTokRepository(t)
			tenant, accounts := shopGrantFixture(t, repo, "seller", 1)
			connections, err := repo.SaveTikTokShopAuthorization(t.Context(), accounts)
			if err != nil {
				t.Fatal(err)
			}
			connection := connections[0].ID
			if _, err := repo.db.Exec(t.Context(), "UPDATE tiktok_shop_seller_grants SET token_expires_at=CURRENT_TIMESTAMP-INTERVAL '1 minute'"); err != nil {
				t.Fatal(err)
			}

			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id := "seller"
				if changed {
					id = "different"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"user_type": 0, "open_id": id, "access_token": "new-access", "refresh_token": "new-refresh", "access_token_expire_in": time.Now().Add(time.Hour).Unix(), "refresh_token_expire_in": time.Now().Add(24 * time.Hour).Unix(), "granted_scopes": []string{}}})
			}))
			defer server.Close()
			provider := provideroauth.NewTikTokShopProvider(provideroauth.TikTokShopConfig{AppKey: "key", AppSecret: "secret", ServiceID: "service", AuthorizationURL: "https://services.tiktokshop.com/open/authorize", TokenURL: server.URL + "/token", RefreshTokenURL: server.URL + "/refresh", APIBaseURL: server.URL, HTTPClient: server.Client()})
			service := usecase.NewPlatformOAuthService(repo, []provideroauth.Provider{provider}, usecase.PlatformOAuthOptions{CredentialEncryptionConfigured: true}, nil)
			_, err = service.EnsureAccessToken(t.Context(), tenant, domain.PlatformTikTokShop, connection, time.Minute)
			if changed && !errors.Is(err, domain.ErrPlatformAuthorizationRequired) {
				t.Fatalf("identity error not mapped: %v", err)
			}
			if !changed && err != nil {
				t.Fatal(err)
			}
			saved, err := repo.GetConnectionTokens(t.Context(), tenant, connection)
			if err != nil {
				t.Fatal(err)
			}
			if saved.ShopSellerOpenID != "seller" {
				t.Fatal("saved principal lost")
			}
			if changed {
				if saved.AccessToken != "old-access" || saved.Scope != "seller.order.info" {
					t.Fatal("invalid refresh changed stored grant")
				}
			} else {
				if saved.AccessToken != "new-access" || saved.Scope != "" {
					t.Fatal("rotated grant not stored")
				}
			}
		})
	}
}
