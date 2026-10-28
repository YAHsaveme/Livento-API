package usecase

import (
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestFacebookCommentAccessAppRolesNeedsNoAllowlistButKeepsEveryOtherCheck(t *testing.T) {
	now := time.Date(2026, time.October, 28, 10, 0, 0, 0, time.UTC)
	policy := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode: "DEVELOPMENT_APP_ROLES", AppID: "app-dev-1", Environment: "development",
		RequiredPermissions: []string{"pages_read_user_content"},
	})
	if err := policy.ConfigurationError(); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"tenant-a", "tenant-new"} {
		connection := facebookAccessConnection(now)
		connection.TenantID = tenant
		connection.ExternalAccountID = "any-page"
		if access := policy.Evaluate(connection, now); !access.Allowed || access.ProductionApprovalPresent {
			t.Fatalf("%s access = %#v", tenant, access)
		}
	}
	for name, tc := range map[string]struct {
		mutate func(*domain.PlatformConnection)
		reason string
	}{
		"missing permission": {func(c *domain.PlatformConnection) {
			c.Metadata["facebook_authorization"] = facebookPermissionEvidence("pages_read_user_content", "declined")
		}, "required_permissions_missing"},
		"no evidence":   {func(c *domain.PlatformConnection) { c.Metadata = map[string]any{} }, "permission_evidence_unavailable"},
		"expired token": {func(c *domain.PlatformConnection) { e := now.Add(-time.Second); c.TokenExpiresAt = &e }, "token_expired"},
		"revoked":       {func(c *domain.PlatformConnection) { c.Status = domain.ConnectionStatusDisconnected }, "connection_not_active"},
	} {
		connection := facebookAccessConnection(now)
		tc.mutate(connection)
		if access := policy.Evaluate(connection, now); access.Allowed || access.BlockedReason != tc.reason {
			t.Fatalf("%s access = %#v", name, access)
		}
	}
	if err := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{Mode: "DEVELOPMENT_APP_ROLES", Environment: "development", RequiredPermissions: []string{"pages_read_user_content"}}).ConfigurationError(); err == nil {
		t.Fatal("app id must stay required")
	}
}

func TestFacebookLiveAccessAppRolesNeedsNoAllowlistButKeepsEveryOtherCheck(t *testing.T) {
	now := time.Now().UTC()
	evidence := func(perms map[string]any) map[string]any {
		return map[string]any{"facebook_authorization": map[string]any{"source": "graph_user_permissions", "checked_at": now.Format(time.RFC3339), "permissions": perms}}
	}
	granted := map[string]any{"pages_manage_posts": "granted", "publish_video": "granted"}
	connection := func() *domain.PlatformConnection {
		return &domain.PlatformConnection{ID: "conn-new", TenantID: "tenant-new", Platform: domain.PlatformFacebook, ExternalAccountID: "page-new", Status: domain.ConnectionStatusActive, Metadata: evidence(granted)}
	}
	policy := NewFacebookLiveAccessPolicy(FacebookLiveAccessPolicyConfig{Mode: "DEVELOPMENT_APP_ROLES", AppID: "app-a", Environment: "test", RequiredPermissions: []string{"pages_manage_posts", "publish_video"}})
	if err := policy.Evaluate(connection(), now); err != nil {
		t.Fatalf("unlisted page with all permissions: %v", err)
	}
	denied := map[string]func(*domain.PlatformConnection){
		"missing live permission": func(c *domain.PlatformConnection) {
			c.Metadata = evidence(map[string]any{"pages_manage_posts": "granted"})
		},
		"no evidence":   func(c *domain.PlatformConnection) { c.Metadata = nil },
		"expired token": func(c *domain.PlatformConnection) { e := now.Add(-time.Second); c.TokenExpiresAt = &e },
		"revoked":       func(c *domain.PlatformConnection) { c.Status = domain.ConnectionStatusDisconnected },
	}
	for name, mutate := range denied {
		c := connection()
		mutate(c)
		if err := policy.Evaluate(c, now); !errors.Is(err, domain.ErrFacebookLiveAccessDenied) {
			t.Fatalf("%s error = %v", name, err)
		}
	}
	bad := NewFacebookLiveAccessPolicy(FacebookLiveAccessPolicyConfig{Mode: "DEVELOPMENT_APP_ROLES", Environment: "test", RequiredPermissions: []string{"publish_video"}})
	if err := bad.Evaluate(connection(), now); !errors.Is(err, domain.ErrFacebookLiveAccessDenied) {
		t.Fatalf("missing app id must fail closed: %v", err)
	}
}
