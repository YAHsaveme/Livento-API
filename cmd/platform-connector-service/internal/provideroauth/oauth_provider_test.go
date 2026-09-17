package provideroauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"github.com/livento/livento/pkg/tiktokshop"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestYouTubeProviderExchangeDiscoversChannel(t *testing.T) {
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("code") != "one-time-code" || r.Form.Get("client_secret") != "secret" {
			t.Fatalf("unexpected token form: %v", r.Form)
		}
		_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","expires_in":3600,"scope":"scope-b scope-a"}`))
	})
	mux.HandleFunc("/channels", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"channel-1","snippet":{"title":"LIVENTO Shop","thumbnails":{"default":{"url":"https://image.example/avatar.jpg"}}}}]}`))
	})

	provider := NewYouTubeProvider(OAuthProviderConfig{
		Platform: "youtube", ClientID: "client", ClientSecret: "secret",
		AuthorizationURL: "https://accounts.example/authorize", TokenURL: server.URL + "/token",
		ProfileURL: server.URL + "/channels", Scopes: []string{"scope-b", "scope-a"},
	})
	accounts, err := provider.Exchange(context.Background(), "one-time-code", "https://livento.example/platforms/oauth/callback")
	if err != nil {
		t.Fatalf("Exchange() error = %v", err)
	}
	if len(accounts) != 1 || accounts[0].ExternalAccountID != "channel-1" || accounts[0].Token.RefreshToken != "refresh" {
		t.Fatalf("accounts = %+v", accounts)
	}
	if got := strings.Join(accounts[0].Token.Scopes, ","); got != "scope-a,scope-b" {
		t.Fatalf("scopes = %q", got)
	}
}

func TestOAuthProviderRefreshPreservesRotatingRefreshToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"new-access","expires_in":1800}`))
	}))
	defer server.Close()
	provider := NewTwitchProvider(OAuthProviderConfig{
		Platform: "twitch", ClientID: "client", ClientSecret: "secret",
		AuthorizationURL: "https://id.example/authorize", TokenURL: server.URL,
		ProfileURL: "https://api.example/users",
	})
	refreshed, err := provider.Refresh(context.Background(), TokenSet{RefreshToken: "keep-me", Scopes: []string{"chat"}})
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if refreshed.AccessToken != "new-access" || refreshed.RefreshToken != "keep-me" || refreshed.AccessExpiresAt.Before(time.Now().UTC()) {
		t.Fatalf("refreshed = %+v", refreshed)
	}
}

func TestTikTokShopSignatureMatchesDocumentedInputOrder(t *testing.T) {
	query := url.Values{"timestamp": {"1234567890"}, "sign": {"ignored"}, "app_key": {"123456"}, "access_token": {"ignored"}}
	secret := "abc000def111"
	message := secret + "/authorization/202309/shopsapp_key123456timestamp1234567890" + secret
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(message))
	want := hex.EncodeToString(mac.Sum(nil))
	if got := tiktokshop.SignRequest("/authorization/202309/shops", query, nil, secret); got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
}
