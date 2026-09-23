package provideroauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func facebookTestProvider(server *httptest.Server) Provider {
	return NewFacebookProvider(OAuthProviderConfig{
		Platform: "facebook", ClientID: "app", ClientSecret: "app-secret",
		AuthorizationURL: "https://www.facebook.com/dialog/oauth",
		TokenURL:         server.URL + "/v26.0/oauth/access_token", ProfileURL: server.URL + "/v26.0/me/accounts",
		Scopes:     []string{"pages_show_list", "pages_manage_posts", "pages_read_user_content"},
		HTTPClient: server.Client(),
	})
}

func facebookTokenFixture(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("grant_type") == "fb_exchange_token" {
		fmt.Fprint(w, `{"access_token":"long-user-token","expires_in":3600}`)
		return
	}
	fmt.Fprint(w, `{"access_token":"short-user-token"}`)
}

func TestFacebookExchangeUsesActualGrantsAndAllPages(t *testing.T) {
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/v26.0/oauth/access_token", facebookTokenFixture)
	permissionsCalls, pageCalls := 0, 0
	checkCredential := func(r *http.Request) {
		t.Helper()
		if r.Header.Get("Authorization") != "Bearer long-user-token" || r.URL.Query().Has("access_token") || r.URL.Query().Get("appsecret_proof") == "" {
			t.Error("discovery must use bearer token and appsecret proof without URL token")
		}
	}
	mux.HandleFunc("/v26.0/me/permissions", func(w http.ResponseWriter, r *http.Request) {
		checkCredential(r)
		permissionsCalls++
		if r.URL.Query().Get("after") == "" {
			json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"permission": "pages_show_list", "status": "granted"}}, "paging": map[string]any{"next": server.URL + "/v26.0/me/permissions?after=grants-2&access_token=must-not-forward", "cursors": map[string]string{"after": "grants-2"}}})
			return
		}
		fmt.Fprint(w, `{"data":[{"permission":"pages_manage_posts","status":"declined"},{"permission":"pages_read_user_content","status":"expired"}]}`)
	})
	mux.HandleFunc("/v26.0/me/accounts", func(w http.ResponseWriter, r *http.Request) {
		checkCredential(r)
		pageCalls++
		if r.URL.Query().Get("after") == "" {
			json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "9007199254740993123", "name": "Page one", "access_token": "page-token-one", "tasks": []string{"CREATE_CONTENT"}}}, "paging": map[string]any{"next": server.URL + "/v26.0/me/accounts?after=pages-2&access_token=must-not-forward", "cursors": map[string]string{"after": "pages-2"}}})
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"9007199254740993123","access_token":"duplicate"},{"id":"page-two","access_token":"page-token-two"},{"id":"ineligible"}]}`)
	})
	accounts, err := facebookTestProvider(server).Exchange(context.Background(), "code", "https://livento.example/callback")
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || permissionsCalls != 2 || pageCalls != 2 || accounts[0].ExternalAccountID != "9007199254740993123" {
		t.Fatalf("accounts=%d permissions=%d pages=%d", len(accounts), permissionsCalls, pageCalls)
	}
	for _, account := range accounts {
		if !reflect.DeepEqual(account.Token.Scopes, []string{"pages_show_list"}) || account.Token.RefreshToken != "" {
			t.Fatal("requested/declined permissions must not become granted scopes")
		}
		evidence := account.Metadata["facebook_authorization"].(map[string]any)
		if evidence["source"] != "graph_user_permissions" || evidence["checked_at"] == "" {
			t.Fatal("missing evidence source/time")
		}
		encoded, _ := json.Marshal(account.Metadata)
		if strings.Contains(string(encoded), "token") || strings.Contains(string(encoded), "app-secret") {
			t.Fatal("credentials leaked into public connection metadata")
		}
	}
	if accounts[0].Token.AccessToken != "page-token-one" || accounts[1].Token.AccessToken != "page-token-two" {
		t.Fatal("each Page must retain its own server-only credential")
	}
}

func TestFacebookPermissionEvidenceFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantError  bool
	}{
		{"empty_grants", `{"data":[]}`, 200, false},
		{"provider_error", `{"error":{"code":190,"message":"secret"}}`, 200, true},
		{"http_error", `secret-token`, 503, true},
		{"invalid_status", `{"data":[{"permission":"pages_manage_posts","status":"unknown"}]}`, 200, true},
		{"conflicting_status", `{"data":[{"permission":"pages_show_list","status":"granted"},{"permission":"pages_show_list","status":"declined"}]}`, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pageCalls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v26.0/oauth/access_token":
					facebookTokenFixture(w, r)
				case "/v26.0/me/permissions":
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				case "/v26.0/me/accounts":
					pageCalls++
					fmt.Fprint(w, `{"data":[{"id":"page","access_token":"page-token"}]}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer server.Close()
			accounts, err := facebookTestProvider(server).Exchange(context.Background(), "code", "https://livento.example/callback")
			if tc.wantError {
				if !errors.Is(err, ErrProvider) || pageCalls != 0 || strings.Contains(err.Error(), "secret") {
					t.Fatal("failed permission lookup must abort discovery without exposing provider data")
				}
			} else if err != nil || len(accounts) != 1 || len(accounts[0].Token.Scopes) != 0 {
				t.Fatal("empty grants must not fall back to requested scopes")
			}
		})
	}
}

func TestFacebookRejectsUntrustedOrRepeatedPagination(t *testing.T) {
	endpoint, _ := url.Parse("https://graph.facebook.com/v26.0/me/accounts")
	for _, raw := range []string{
		"https://attacker.invalid/v26.0/me/accounts?after=two",
		"https://graph.facebook.com.attacker.invalid/v26.0/me/accounts?after=two",
		"http://graph.facebook.com/v26.0/me/accounts?after=two",
		"https://graph.facebook.com/v26.0/another/accounts?after=two",
		"https://user@graph.facebook.com/v26.0/me/accounts?after=two",
		"https://graph.facebook.com/v26.0/me/accounts",
	} {
		if _, err := facebookNextCursor(endpoint, facebookPaging{Next: raw}, map[string]bool{}); !errors.Is(err, ErrProvider) {
			t.Errorf("untrusted pagination accepted: %s", raw)
		}
	}
	paging := facebookPaging{Next: endpoint.String() + "?after=two"}
	seen := map[string]bool{}
	if cursor, err := facebookNextCursor(endpoint, paging, seen); err != nil || cursor != "two" {
		t.Fatal("valid cursor rejected")
	}
	if _, err := facebookNextCursor(endpoint, paging, seen); !errors.Is(err, ErrProvider) {
		t.Fatal("pagination loop accepted")
	}
}

func TestFacebookNeverFollowsCredentialRedirect(t *testing.T) {
	redirectHits := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirectHits++ }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	_, err := facebookTestProvider(server).Exchange(context.Background(), "code", "https://livento.example/callback")
	if !errors.Is(err, ErrProvider) || redirectHits != 0 {
		t.Fatal("credential request followed redirect")
	}
}
