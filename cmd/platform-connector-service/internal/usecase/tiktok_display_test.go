package usecase

import (
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTikTokDisplayAccountScopeAndExactCounters(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"data":{"videos":[{"id":"7548876543210987654","view_count":9007199254740993,"like_count":0}],"has_more":false},"error":{"code":"ok"}}`))
	}))
	defer server.Close()
	c := tiktok.NewClient("key", "secret")
	c.BaseURL = server.URL
	c.HTTPClient = server.Client()
	tokens := &domain.StoredConnectionTokens{TenantID: "tenant", ConnectionID: "connection", ExternalAccountID: "account", Platform: domain.PlatformTikTok, Status: domain.ConnectionStatusActive, AccessToken: "token", AccessExpiresAt: time.Now().Add(time.Hour), Scope: "user.info.basic"}
	repo := &fakePlatformRepo{tokens: tokens}
	u := NewTikTokUsecase(repo, c, nil, nil)
	if _, err := u.ListVideos(t.Context(), "tenant", "connection", ""); !errors.Is(err, domain.ErrTikTokVideoListScope) {
		t.Fatalf("missing grant accepted: %v", err)
	}
	tokens.Scope = "video.list"
	tokens.Platform = domain.PlatformYouTube
	if _, err := u.ListVideos(t.Context(), "tenant", "connection", ""); !errors.Is(err, domain.ErrConnectionNotFound) {
		t.Fatalf("wrong provider accepted: %v", err)
	}
	tokens.Platform = domain.PlatformTikTok
	if _, err := u.ListVideos(t.Context(), "other", "connection", ""); !errors.Is(err, domain.ErrConnectionNotFound) {
		t.Fatalf("wrong tenant accepted: %v", err)
	}
	if _, err := u.ListVideos(t.Context(), "tenant", "connection", "-1"); !errors.Is(err, domain.ErrValidation) {
		t.Fatal("negative cursor accepted")
	}
	if _, err := u.QueryVideos(t.Context(), "tenant", "connection", domain.TikTokVideoQuery{VideoIDs: []string{"1.5"}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatal("invalid ID accepted")
	}
	if calls != 0 {
		t.Fatal("invalid request sent provider credentials")
	}
	page, err := u.ListVideos(t.Context(), "tenant", "connection", "")
	if err != nil || calls != 1 || *page.Videos[0].ViewCount != "9007199254740993" || *page.Videos[0].LikeCount != "0" || page.Videos[0].CommentCount != nil {
		t.Fatalf("counter contract wrong: %+v %v", page, err)
	}
}
func TestTikTokDisplayMapsProviderDenialAndQuota(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
		want   error
	}{
		{"scope_not_authorized", 403, domain.ErrTikTokVideoListScope},
		{"access_token_invalid", 401, domain.ErrPlatformAuthorizationRequired},
		{"rate_limit_exceeded", 429, domain.ErrTikTokDisplayRateLimited},
		{"internal_error", 500, domain.ErrTikTokDisplayUnavailable},
	} {
		if _, err := displayVideoResult(nil, &tiktok.DisplayAPIError{Code: tc.code, HTTPStatus: tc.status}); !errors.Is(err, tc.want) {
			t.Fatalf("code %s: %v", tc.code, err)
		}
	}
}
