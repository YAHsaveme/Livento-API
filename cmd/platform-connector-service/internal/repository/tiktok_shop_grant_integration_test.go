package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func shopGrantFixture(t *testing.T, repo *postgresPlatformRepo, seller string, count int) (string, []domain.AuthorizedShopConnection) {
	t.Helper()
	tenant, _ := refreshTestConnection(t, repo)
	now := time.Now().UTC().Truncate(time.Second)
	accounts := make([]domain.AuthorizedShopConnection, 0, count)
	for i := range count {
		accounts = append(accounts, domain.AuthorizedShopConnection{Tokens: domain.StoredConnectionTokens{TenantID: tenant, Platform: domain.PlatformTikTokShop, ExternalAccountID: fmt.Sprintf("shop-%d", i), ShopSellerOpenID: seller, AccessToken: "old-access", RefreshToken: "old-refresh", AccessExpiresAt: now.Add(time.Hour), RefreshExpiresAt: now.Add(24 * time.Hour), Scope: "seller.order.info", Status: domain.ConnectionStatusActive}, Name: fmt.Sprintf("Shop %d", i), Metadata: map[string]any{"shop_cipher": fmt.Sprintf("cipher-%d", i)}})
	}
	return tenant, accounts
}

func TestPostgresShopGrantSharesRotationAcrossShops(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, accounts := shopGrantFixture(t, repo, "seller", 2)
	connections, err := repo.SaveTikTokShopAuthorization(t.Context(), accounts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.db.Exec(t.Context(), "UPDATE tiktok_shop_seller_grants SET token_expires_at=CURRENT_TIMESTAMP-INTERVAL '1 minute'"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("refresh_token") != "old-refresh" {
			t.Error("used stale or unexpected refresh token")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"user_type": 0, "open_id": "seller", "access_token": "new-access", "refresh_token": "new-refresh", "access_token_expire_in": time.Now().Add(time.Hour).Unix(), "refresh_token_expire_in": time.Now().Add(24 * time.Hour).Unix(), "granted_scopes": []string{}}})
	}))
	defer server.Close()
	provider := provideroauth.NewTikTokShopProvider(provideroauth.TikTokShopConfig{AppKey: "key", AppSecret: "secret", ServiceID: "service", AuthorizationURL: "https://services.tiktokshop.com/open/authorize", TokenURL: server.URL + "/token", RefreshTokenURL: server.URL + "/refresh", APIBaseURL: server.URL, HTTPClient: server.Client()})
	service := usecase.NewPlatformOAuthService(repo, []provideroauth.Provider{provider}, usecase.PlatformOAuthOptions{CredentialEncryptionConfigured: true}, nil)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := service.EnsureAccessToken(t.Context(), tenant, domain.PlatformTikTokShop, connections[i%2].ID, time.Minute)
			if err != nil || got != "new-access" {
				t.Errorf("token=%q err=%v", got, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("provider refresh calls=%d", calls.Load())
	}
	for _, conn := range connections {
		tokens, err := repo.GetConnectionTokens(t.Context(), tenant, conn.ID)
		if err != nil || tokens.AccessToken != "new-access" || tokens.RefreshToken != "new-refresh" || tokens.Scope != "" {
			t.Fatalf("shared grant inconsistent: %v", err)
		}
		public, err := repo.GetConnection(t.Context(), tenant, conn.ID)
		if err != nil || len(public.Metadata["scopes"].([]any)) != 0 {
			t.Fatal("public scope metadata stale")
		}
	}
	var grants, copies int
	if err := repo.db.QueryRow(t.Context(), "SELECT count(*) FROM tiktok_shop_seller_grants").Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if err := repo.db.QueryRow(t.Context(), "SELECT count(*) FROM platform_connections WHERE platform='tiktok_shop' AND (access_token IS NOT NULL OR refresh_token IS NOT NULL OR access_token_ciphertext IS NOT NULL OR refresh_token_ciphertext IS NOT NULL)").Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if grants != 1 || copies != 0 {
		t.Fatalf("grants=%d token copies=%d", grants, copies)
	}
}

func TestPostgresShopAuthorizationRollsBackAndRemovesMissingShops(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, accounts := shopGrantFixture(t, repo, "seller", 2)
	connections, err := repo.SaveTikTokShopAuthorization(t.Context(), accounts)
	if err != nil {
		t.Fatal(err)
	}
	invalid := append([]domain.AuthorizedShopConnection{}, accounts...)
	for i := range invalid {
		invalid[i].Tokens.AccessToken = "replacement"
	}
	invalid[1].Tokens.ConnectionID = "invalid-uuid"
	if _, err := repo.SaveTikTokShopAuthorization(t.Context(), invalid); err == nil {
		t.Fatal("expected transactional write failure")
	}
	for _, conn := range connections {
		got, err := repo.GetConnectionTokens(t.Context(), tenant, conn.ID)
		if err != nil || got.AccessToken != "old-access" {
			t.Fatal("partial authorization committed")
		}
	}
	accounts = accounts[:1]
	accounts[0].Tokens.AccessToken = "new-authorization"
	if _, err := repo.SaveTikTokShopAuthorization(t.Context(), accounts); err != nil {
		t.Fatal(err)
	}
	removed, err := repo.GetConnectionTokens(t.Context(), tenant, connections[1].ID)
	if err != nil || removed.Status != domain.ConnectionStatusDisconnected || removed.AccessToken != "" {
		t.Fatal("removed shop retains access")
	}
	if err := repo.MarkConnectionDisconnected(t.Context(), tenant, connections[0].ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := repo.db.QueryRow(t.Context(), "SELECT count(*) FROM tiktok_shop_seller_grants").Scan(&count); err != nil || count != 0 {
		t.Fatal("last disconnect retained credential")
	}
}

func TestPostgresShopRefreshCannotOverwriteReconnectOrDisconnect(t *testing.T) {
	for _, action := range []string{"reconnect", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			repo := isolatedTikTokRepository(t)
			tenant, accounts := shopGrantFixture(t, repo, "seller", 2)
			connections, err := repo.SaveTikTokShopAuthorization(t.Context(), accounts)
			if err != nil {
				t.Fatal(err)
			}
			started, release := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := repo.WithConnectionTokenRefresh(t.Context(), tenant, connections[0].ID, func(ctx context.Context, current *domain.StoredConnectionTokens) (bool, error) {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return false, ctx.Err()
					}
					current.AccessToken = "stale-refresh"
					return true, nil
				})
				done <- err
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("refresh never started")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			if action == "reconnect" {
				for i := range accounts {
					accounts[i].Tokens.AccessToken = "reconnected"
				}
				_, err = repo.SaveTikTokShopAuthorization(ctx, accounts)
			} else {
				err = repo.MarkConnectionDisconnected(ctx, tenant, connections[0].ID)
			}
			cancel()
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, domain.ErrConnectionNotFound) {
				t.Fatalf("stale refresh=%v", err)
			}
			other, err := repo.GetConnectionTokens(t.Context(), tenant, connections[1].ID)
			if err != nil {
				t.Fatal(err)
			}
			want := "old-access"
			if action == "reconnect" {
				want = "reconnected"
			}
			if other.AccessToken != want {
				t.Fatal("stale refresh changed shared credential")
			}
		})
	}
}
