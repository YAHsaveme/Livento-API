package repository

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostgresShopOAuthStoresEntireSellerAuthorization(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, _ := refreshTestConnection(t, repo)
	var exchanges atomic.Int32
	now := time.Now().UTC().Truncate(time.Second)
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			exchanges.Add(1)
			if r.URL.Query().Get("auth_code") != "single-use-code" {
				t.Error("wrong code")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"user_type": 0, "open_id": "seller", "access_token": "access", "refresh_token": "refresh", "access_token_expire_in": now.Add(time.Hour).Unix(), "refresh_token_expire_in": now.Add(24 * time.Hour).Unix(), "granted_scopes": []string{"seller.authorization.info"}}})
			return
		}
		if r.URL.Path != "/authorization/202309/shops" || r.Header.Get("x-tts-access-token") != "access" {
			t.Error("wrong authorized shop request")
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"shops":[{"id":"9007199254740993","cipher":"cipher-a","name":"A"},{"id":"9007199254740994","cipher":"cipher-b","name":"B"}]}}`))
	}))
	defer s.Close()
	p := provideroauth.NewTikTokShopProvider(provideroauth.TikTokShopConfig{AppKey: "key", AppSecret: "secret", ServiceID: "service", AuthorizationURL: "https://services.tiktokshop.com/open/authorize", TokenURL: s.URL + "/token", RefreshTokenURL: s.URL + "/refresh", APIBaseURL: s.URL, HTTPClient: s.Client()})
	service := usecase.NewPlatformOAuthService(repo, []provideroauth.Provider{p}, usecase.PlatformOAuthOptions{StateSecret: strings.Repeat("s", 32), StateTTL: 5 * time.Minute, CredentialEncryptionConfigured: true, AllowedRedirectOrigins: []string{"https://livento.example"}}, nil)
	redirect := "https://livento.example/platforms/oauth/callback"
	auth, err := service.BuildAuthorizationURL(t.Context(), tenant, "actor", domain.PlatformTikTokShop, redirect)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.ExchangeCode(t.Context(), tenant, "actor", domain.PlatformTikTokShop, "single-use-code", auth.State, redirect)
	if err != nil || len(result.Connections) != 2 {
		t.Fatalf("exchange=%v error=%v", result, err)
	}
	for _, connection := range result.Connections {
		tokens, err := repo.GetConnectionTokens(t.Context(), tenant, connection.ID)
		if err != nil || tokens.ShopGrantID != "seller" || tokens.AccessToken != "access" || tokens.Scope != "seller.authorization.info" {
			t.Fatalf("saved grant invalid: %v", err)
		}
		if connection.Metadata["connected_by"] != "actor" || connection.Metadata["authorization_granted_at_unix"] == nil {
			t.Fatal("authorization metadata lost")
		}
	}
	if _, err := service.ExchangeCode(t.Context(), tenant, "actor", domain.PlatformTikTokShop, "single-use-code", auth.State, redirect); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
		t.Fatalf("replay=%v", err)
	}
	if exchanges.Load() != 1 {
		t.Fatal("code exchanged more than once")
	}
}

func TestPostgresShopGrantTenantIsolationAndSingleConnectionPool(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, a := shopGrantFixture(t, repo, "seller", 1)
	other, b := shopGrantFixture(t, repo, "other-seller", 1)
	connections, err := repo.SaveTikTokShopAuthorization(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetConnectionTokens(t.Context(), other, connections[0].ID); !errors.Is(err, domain.ErrConnectionNotFound) {
		t.Fatalf("cross tenant read=%v", err)
	}
	if _, err := repo.SaveTikTokShopAuthorization(t.Context(), append(a, b...)); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("mixed tenant grant=%v", err)
	}
	if _, err := repo.db.Exec(t.Context(), `UPDATE platform_connections SET platform='tiktok_shop',tiktok_shop_seller_id='seller' WHERE tenant_id=$1`, other); err == nil {
		t.Fatal("cross tenant grant membership accepted")
	}
	cfg := repo.db.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	single := &postgresPlatformRepo{db: pool, keyring: repo.keyring}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err = single.WithConnectionTokenRefresh(ctx, tenant, connections[0].ID, func(_ context.Context, current *domain.StoredConnectionTokens) (bool, error) {
		current.AccessToken = "rotated"
		return true, nil
	})
	if err != nil {
		t.Fatalf("single-pool refresh=%v", err)
	}
	if err := single.MarkConnectionDisconnected(ctx, tenant, connections[0].ID); err != nil {
		t.Fatal(err)
	}
	got, err := single.GetConnectionTokens(ctx, tenant, connections[0].ID)
	if err != nil || got.AccessToken != "" || got.Status != domain.ConnectionStatusDisconnected {
		t.Fatal("disconnected membership retains token")
	}
}
