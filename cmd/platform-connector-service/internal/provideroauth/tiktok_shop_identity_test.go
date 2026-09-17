package provideroauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTikTokShopExchangeRetainsAuthorizedShopCipherAndRejectsInventedIdentity(t *testing.T) {
	for _, test := range []struct {
		name, sellerID string
		shops          []tikTokShop
		valid          bool
	}{
		{name: "authorized shop", sellerID: "seller-1", shops: []tikTokShop{{ID: "shop-1", Name: "Fixture shop", Cipher: "opaque-shop-cipher", Region: "VN"}}, valid: true},
		{name: "missing cipher", sellerID: "seller-1", shops: []tikTokShop{{ID: "shop-1"}}},
		{name: "missing shop id", sellerID: "seller-1", shops: []tikTokShop{{Cipher: "opaque"}}},
		{name: "missing all identities"},
		{name: "seller waiting for shops", sellerID: "seller-1", valid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/token" {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh", "open_id": test.sellerID, "user_type": 0, "access_token_expire_in": time.Now().Add(time.Hour).Unix(), "refresh_token_expire_in": time.Now().Add(24 * time.Hour).Unix(), "granted_scopes": []string{"seller.authorization.info"}}})
					return
				}
				if r.URL.Path != "/authorization/202309/shops" || r.Header.Get("x-tts-access-token") != "fixture-access" || r.URL.Query().Get("sign") == "" {
					t.Errorf("invalid shop request path/header/signature")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"shops": test.shops}})
			}))
			defer server.Close()
			provider := NewTikTokShopProvider(TikTokShopConfig{AppKey: "fixture-key", AppSecret: "fixture-secret", ServiceID: "fixture-service", AuthorizationURL: "https://services.tiktokshop.com/open/authorize", TokenURL: server.URL + "/token", RefreshTokenURL: server.URL + "/refresh", APIBaseURL: server.URL, HTTPClient: server.Client()})
			accounts, err := provider.Exchange(context.Background(), "fixture-code", "")
			if !test.valid {
				if !errors.Is(err, ErrProvider) || len(accounts) > 0 {
					t.Fatalf("must reject unresolved identity: accounts=%d err=%v", len(accounts), err)
				}
				return
			}
			if err != nil || len(accounts) != 1 {
				t.Fatalf("accounts=%d err=%v", len(accounts), err)
			}
			if len(test.shops) > 0 {
				if accounts[0].ExternalAccountID != "shop-1" || accounts[0].Metadata["shop_cipher"] != "opaque-shop-cipher" || accounts[0].Metadata["seller_open_id"] != "seller-1" {
					t.Fatal("authorized shop identity was not retained")
				}
			} else if accounts[0].ExternalAccountID != "seller-1" || accounts[0].Metadata["authorization_pending_shop_sync"] != true {
				t.Fatal("pending shop account must use real seller identity")
			}
		})
	}
}
