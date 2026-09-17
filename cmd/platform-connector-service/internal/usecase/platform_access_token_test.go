package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
)

type accessTokenProvider struct {
	platform  string
	refreshed provideroauth.TokenSet
	err       error
	calls     int
}

func (p *accessTokenProvider) Platform() string                             { return p.platform }
func (p *accessTokenProvider) Configured() bool                             { return true }
func (p *accessTokenProvider) MissingConfiguration() []string               { return nil }
func (p *accessTokenProvider) Scopes() []string                             { return []string{"youtube"} }
func (p *accessTokenProvider) AuthorizationURL(_, _ string) (string, error) { return "", nil }
func (p *accessTokenProvider) Exchange(context.Context, string, string) ([]provideroauth.Account, error) {
	return nil, nil
}
func (p *accessTokenProvider) Refresh(context.Context, provideroauth.TokenSet) (provideroauth.TokenSet, error) {
	p.calls++
	return p.refreshed, p.err
}

func TestEnsureAccessTokenRefreshesBeforeExpiryAndPersistsRotation(t *testing.T) {
	now := time.Date(2026, 8, 24, 1, 0, 0, 0, time.UTC)
	repository := &fakePlatformRepo{
		connection: &domain.PlatformConnection{ID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube, Status: domain.ConnectionStatusActive},
		tokens: &domain.StoredConnectionTokens{
			ConnectionID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube,
			ExternalAccountID: "channel-1", AccessToken: "old-access", RefreshToken: "keep-refresh",
			AccessExpiresAt: now.Add(time.Minute), Scope: "scope-a", Status: domain.ConnectionStatusActive,
		},
	}
	provider := &accessTokenProvider{platform: domain.PlatformYouTube, refreshed: provideroauth.TokenSet{
		AccessToken: "new-access", RefreshToken: "rotated-refresh", AccessExpiresAt: now.Add(time.Hour), Scopes: []string{"scope-a"},
	}}
	service := NewPlatformOAuthService(repository, []provideroauth.Provider{provider}, PlatformOAuthOptions{CredentialEncryptionConfigured: true}, catalogClock{now: now})

	token, err := service.EnsureAccessToken(context.Background(), "tenant-1", domain.PlatformYouTube, "connection-1", 5*time.Minute)
	if err != nil {
		t.Fatalf("EnsureAccessToken() error = %v", err)
	}
	if token != "new-access" || provider.calls != 1 {
		t.Fatalf("token/calls = %q/%d", token, provider.calls)
	}
	if repository.updatedTokens == nil || repository.updatedTokens.RefreshToken != "rotated-refresh" || repository.updatedStatus != domain.ConnectionStatusActive {
		t.Fatalf("persisted token/status = %#v/%q", repository.updatedTokens, repository.updatedStatus)
	}
}

func TestEnsureAccessTokenDoesNotRefreshHealthyToken(t *testing.T) {
	now := time.Date(2026, 8, 24, 1, 0, 0, 0, time.UTC)
	repository := &fakePlatformRepo{
		connection: &domain.PlatformConnection{ID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube, Status: domain.ConnectionStatusActive},
		tokens:     &domain.StoredConnectionTokens{ConnectionID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube, ExternalAccountID: "channel-1", Status: domain.ConnectionStatusActive, AccessToken: "healthy", AccessExpiresAt: now.Add(time.Hour)},
	}
	provider := &accessTokenProvider{platform: domain.PlatformYouTube}
	service := NewPlatformOAuthService(repository, []provideroauth.Provider{provider}, PlatformOAuthOptions{CredentialEncryptionConfigured: true}, catalogClock{now: now})

	token, err := service.EnsureAccessToken(context.Background(), "tenant-1", domain.PlatformYouTube, "connection-1", 5*time.Minute)
	if err != nil || token != "healthy" || provider.calls != 0 {
		t.Fatalf("token/error/calls = %q/%v/%d", token, err, provider.calls)
	}
}

func TestEnsureAccessTokenFailsClosedWithoutRefreshCapability(t *testing.T) {
	now := time.Date(2026, 8, 24, 1, 0, 0, 0, time.UTC)
	repository := &fakePlatformRepo{
		connection: &domain.PlatformConnection{ID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube, Status: domain.ConnectionStatusActive},
		tokens:     &domain.StoredConnectionTokens{ConnectionID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube, ExternalAccountID: "channel-1", Status: domain.ConnectionStatusActive, AccessToken: "expired", AccessExpiresAt: now.Add(-time.Minute)},
	}
	service := NewPlatformOAuthService(repository, nil, PlatformOAuthOptions{CredentialEncryptionConfigured: true}, catalogClock{now: now})

	_, err := service.EnsureAccessToken(context.Background(), "tenant-1", domain.PlatformYouTube, "connection-1", 5*time.Minute)
	if !errors.Is(err, domain.ErrPlatformAuthorizationRequired) {
		t.Fatalf("error = %v", err)
	}
}

func TestEnsureAccessTokenRejectsDisconnectedAndCrossAccountSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*domain.StoredConnectionTokens)
	}{
		{"disconnected", func(v *domain.StoredConnectionTokens) { v.Status = domain.ConnectionStatusDisconnected }},
		{"tenant", func(v *domain.StoredConnectionTokens) { v.TenantID = "other" }},
		{"platform", func(v *domain.StoredConnectionTokens) { v.Platform = domain.PlatformTikTokShop }},
		{"connection", func(v *domain.StoredConnectionTokens) { v.ConnectionID = "other" }},
		{"missing account", func(v *domain.StoredConnectionTokens) { v.ExternalAccountID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens := &domain.StoredConnectionTokens{ConnectionID: "connection", TenantID: "tenant", Platform: domain.PlatformYouTube, ExternalAccountID: "channel", Status: domain.ConnectionStatusActive, AccessToken: "token", RefreshToken: "refresh", AccessExpiresAt: time.Now().Add(time.Hour)}
			tc.mutate(tokens)
			repo := &fakePlatformRepo{tokens: tokens}
			provider := &accessTokenProvider{platform: domain.PlatformYouTube}
			service := NewPlatformOAuthService(repo, []provideroauth.Provider{provider}, PlatformOAuthOptions{CredentialEncryptionConfigured: true}, nil)
			token, err := service.EnsureAccessToken(t.Context(), "tenant", domain.PlatformYouTube, "connection", time.Minute)
			if err == nil || token != "" || provider.calls != 0 {
				t.Fatalf("invalid identity/status exposed token or called provider: %v", err)
			}
		})
	}
}
