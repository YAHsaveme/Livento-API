package usecase

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

func TestTikTokRefreshPersistsGrantedScopesAndRejectsWrongAccount(t *testing.T) {
	for _, tc := range []struct {
		name, open, scope string
		reject            bool
	}{
		{"reduced scopes", "open", "user.info.basic", false},
		{"empty scopes", "open", "", false},
		{"wrong account", "other", "video.publish", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			repo := &fakePlatformRepo{tokens: &domain.StoredConnectionTokens{ConnectionID: "connection", TenantID: "tenant", Platform: domain.PlatformTikTok, ExternalAccountID: "open", Status: domain.ConnectionStatusActive, AccessToken: "old", RefreshToken: "refresh", AccessExpiresAt: now.Add(-time.Minute), RefreshExpiresAt: now.Add(time.Hour), Scope: "video.publish user.info.basic"}}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "refresh" {
					t.Error("unexpected token request")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600,"refresh_expires_in":7200,"open_id":"` + tc.open + `","scope":"` + tc.scope + `"}`))
			}))
			defer server.Close()
			client := tiktok.NewClient("key", "secret")
			client.BaseURL = server.URL
			client.HTTPClient = server.Client()
			uc := NewTikTokUsecaseWithOptions(repo, client, nil, catalogClock{now: now}, TikTokOptions{CredentialEncryptionConfigured: true}).(*tiktokUsecase)
			_, err := uc.ensureValidAccessToken(t.Context(), "tenant", "connection")
			if calls != 1 {
				t.Fatalf("refresh calls=%d", calls)
			}
			if tc.reject {
				if !errors.Is(err, domain.ErrPlatformAuthorizationRequired) || repo.updatedTokens != nil {
					t.Fatalf("wrong account accepted: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if repo.updatedTokens == nil || repo.updatedTokens.Scope != tc.scope || repo.updatedTokens.RefreshToken != "new-refresh" {
				t.Fatal("rotation/granted scopes not persisted")
			}
		})
	}
}
