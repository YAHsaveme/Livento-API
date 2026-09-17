package usecase

import (
	"context"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

func TestTikTokPostingReadinessRequiresActiveAccountGrantedScope(t *testing.T) {
	for _, test := range []struct {
		name             string
		configuredScopes []string
		connection       *domain.PlatformConnection
		connectionID     string
		wantScope        bool
		wantPublish      bool
	}{
		{
			name:             "configured scope without account grant",
			configuredScopes: []string{"user.info.basic", "video.publish"},
			connection:       readinessTikTokConnection(domain.ConnectionStatusActive, "user.info.basic"),
			connectionID:     "connection-1",
		},
		{
			name:             "account grant remains valid when default scopes change",
			configuredScopes: []string{"user.info.basic"},
			connection:       readinessTikTokConnection(domain.ConnectionStatusActive, "user.info.basic", "video.publish"),
			connectionID:     "connection-1", wantScope: true, wantPublish: true,
		},
		{
			name:             "no selected account",
			configuredScopes: []string{"video.publish"},
			connection:       readinessTikTokConnection(domain.ConnectionStatusActive, "video.publish"),
		},
		{
			name:             "unknown account",
			configuredScopes: []string{"video.publish"}, connectionID: "unknown-connection",
		},
		{
			name:         "disconnected account",
			connection:   readinessTikTokConnection(domain.ConnectionStatusDisconnected, "video.publish"),
			connectionID: "connection-1", wantScope: true,
		},
		{
			name:         "expired account",
			connection:   readinessTikTokConnection(domain.ConnectionStatusExpired, "video.publish"),
			connectionID: "connection-1", wantScope: true,
		},
		{
			name:             "account belongs to another tenant",
			configuredScopes: []string{"video.publish"}, connectionID: "connection-1",
			connection: &domain.PlatformConnection{
				ID: "connection-1", TenantID: "other-tenant", Platform: domain.PlatformTikTok,
				Status: domain.ConnectionStatusActive, Metadata: map[string]any{"scopes": []string{"video.publish"}},
			},
		},
		{
			name:             "account belongs to another platform",
			configuredScopes: []string{"video.publish"}, connectionID: "connection-1",
			connection: &domain.PlatformConnection{
				ID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformTikTokShop,
				Status: domain.ConnectionStatusActive, Metadata: map[string]any{"scopes": []string{"video.publish"}},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := tiktok.NewClient("test-client-key", "test-client-secret")
			client.ConfigureOAuth("https://livento.example/tiktok/oauth/callback", test.configuredScopes, "")
			service := NewTikTokUsecaseWithOptions(
				&fakePlatformRepo{connection: test.connection}, client, nil, fixedClock{},
				TikTokOptions{OAuthStateSecret: strings.Repeat("s", 32), CredentialEncryptionConfigured: true},
			)
			readiness, err := service.GetReadiness(context.Background(), "tenant-1", test.connectionID)
			if err != nil {
				t.Fatalf("GetReadiness() error = %v", err)
			}
			if !readiness.CanConnectAccount {
				t.Fatal("configured app must remain available for account authorization")
			}
			if readiness.ContentPosting.EnabledByScope != test.wantScope {
				t.Errorf("EnabledByScope = %v, want %v", readiness.ContentPosting.EnabledByScope, test.wantScope)
			}
			if readiness.CanPublishDirectPost != test.wantPublish {
				t.Errorf("CanPublishDirectPost = %v, want %v", readiness.CanPublishDirectPost, test.wantPublish)
			}
		})
	}
}

func readinessTikTokConnection(status string, scopes ...string) *domain.PlatformConnection {
	return &domain.PlatformConnection{
		ID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformTikTok,
		Status: status, Metadata: map[string]any{"scopes": scopes},
	}
}
