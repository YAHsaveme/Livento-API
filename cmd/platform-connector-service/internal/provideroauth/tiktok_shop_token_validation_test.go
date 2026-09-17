package provideroauth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func shopTokenProvider(server *httptest.Server) Provider {
	return NewTikTokShopProvider(TikTokShopConfig{AppKey: "app", AppSecret: "secret", ServiceID: "service", AuthorizationURL: "https://services.tiktokshop.com/open/authorize", TokenURL: server.URL + "/token", RefreshTokenURL: server.URL + "/refresh", APIBaseURL: server.URL, HTTPClient: server.Client()})
}
func shopTokenPayload() map[string]any {
	return map[string]any{"code": 0, "data": map[string]any{"access_token": "new-access", "refresh_token": "new-refresh", "open_id": "seller", "user_type": 0, "access_token_expire_in": time.Now().Add(time.Hour).Unix(), "refresh_token_expire_in": time.Now().Add(24 * time.Hour).Unix()}}
}
func TestTikTokShopRejectsNonSellerBeforeShopLookup(t *testing.T) {
	for _, kind := range []string{"creator", "partner", "missing type", "missing identity", "missing code", "null code", "duration instead of timestamp", "missing refresh"} {
		t.Run(kind, func(t *testing.T) {
			payload := shopTokenPayload()
			data := payload["data"].(map[string]any)
			switch kind {
			case "duration instead of timestamp":
				data["access_token_expire_in"] = 3600
			case "missing refresh":
				delete(data, "refresh_token")
			case "creator":
				data["user_type"] = 1
			case "partner":
				data["user_type"] = 3
			case "missing type":
				delete(data, "user_type")
			case "missing identity":
				delete(data, "open_id")
			case "missing code":
				delete(payload, "code")
			case "null code":
				payload["code"] = nil
			}
			shops := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/token" {
					shops++
				}
				_ = json.NewEncoder(w).Encode(payload)
			}))
			defer server.Close()
			accounts, err := shopTokenProvider(server).Exchange(t.Context(), "code", "")
			if err == nil || len(accounts) != 0 || shops != 0 {
				t.Fatalf("invalid authorization was used: shops=%d err=%v", shops, err)
			}
		})
	}
}
func TestTikTokShopRefreshRevalidatesSellerAndExplicitGrants(t *testing.T) {
	for _, kind := range []string{"same seller", "explicit empty grants", "changed seller", "creator", "missing type", "missing identity", "missing code", "missing saved seller", "expired access", "missing refresh"} {
		t.Run(kind, func(t *testing.T) {
			payload := shopTokenPayload()
			data := payload["data"].(map[string]any)
			current := TokenSet{ShopSellerOpenID: "seller", RefreshToken: "old-refresh", Scopes: []string{"seller.order.info"}}
			switch kind {
			case "same seller":
				data["granted_scopes"] = []string{"seller.authorization.info"}
			case "explicit empty grants":
				data["granted_scopes"] = []string{}
			case "changed seller":
				data["open_id"] = "other"
			case "creator":
				data["user_type"] = 1
			case "missing type":
				delete(data, "user_type")
			case "missing identity":
				delete(data, "open_id")
			case "missing code":
				delete(payload, "code")
			case "expired access":
				data["access_token_expire_in"] = time.Now().Add(-time.Minute).Unix()
			case "missing refresh":
				delete(data, "refresh_token")
			case "missing saved seller":
				current.ShopSellerOpenID = ""
			}
			calls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; _ = json.NewEncoder(w).Encode(payload) }))
			defer server.Close()
			got, err := shopTokenProvider(server).Refresh(t.Context(), current)
			valid := kind == "same seller" || kind == "explicit empty grants"
			if (err == nil) != valid {
				t.Fatalf("unexpected result: %v", err)
			}
			if valid && (got.AccessToken != "new-access" || got.ShopSellerOpenID != "seller" || got.RefreshToken != "new-refresh") {
				t.Fatal("rotation lost principal")
			}
			if kind == "explicit empty grants" && (got.Scopes == nil || len(got.Scopes) != 0) {
				t.Fatal("old grant survived explicit revocation")
			}
			if kind == "missing saved seller" && (calls != 0 || !errors.Is(err, ErrSellerAuthorizationRequired)) {
				t.Fatal("unbound refresh reached provider")
			}
		})
	}
}
func TestTikTokShopDoesNotForwardCredentialsOnRedirect(t *testing.T) {
	follow := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
			return
		}
		follow++
	}))
	defer server.Close()
	if _, err := shopTokenProvider(server).Exchange(t.Context(), "code", ""); err == nil || follow != 0 {
		t.Fatal("followed a credential-bearing redirect")
	}
}
