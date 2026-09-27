package usecase

import (
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestFacebookLiveAccessRequiresItsOwnLiveApprovalAndPermissionEvidence(t *testing.T) {
	now := time.Now().UTC()
	connection := &domain.PlatformConnection{ID: "connection-a", TenantID: "tenant-a", Platform: domain.PlatformFacebook, ExternalAccountID: "page-a", Status: domain.ConnectionStatusActive, Metadata: map[string]any{"facebook_authorization": map[string]any{"source": "graph_user_permissions", "checked_at": now.Format(time.RFC3339), "permissions": map[string]any{"pages_manage_posts": "granted"}}}}
	policy := NewFacebookLiveAccessPolicy(FacebookLiveAccessPolicyConfig{Mode: "PRODUCTION", AppID: "app-a", Environment: "production", ProductionApproved: false, RequiredPermissions: []string{"pages_manage_posts"}})
	if err := policy.Evaluate(connection, now); !errors.Is(err, domain.ErrFacebookLiveAccessDenied) {
		t.Fatalf("production without live approval error = %v", err)
	}
	policy = NewFacebookLiveAccessPolicy(FacebookLiveAccessPolicyConfig{Mode: "DEVELOPMENT_TEST", AppID: "app-a", Environment: "test", RequiredPermissions: []string{"pages_manage_posts", "publish_video"}, DevelopmentAllowlist: []FacebookDevelopmentAsset{{TenantID: "tenant-a", ConnectionID: "connection-a", PageID: "page-a", AppID: "app-a", Environment: "test"}}})
	if err := policy.Evaluate(connection, now); !errors.Is(err, domain.ErrFacebookLiveAccessDenied) {
		t.Fatalf("missing Live-only permission error = %v", err)
	}
}
