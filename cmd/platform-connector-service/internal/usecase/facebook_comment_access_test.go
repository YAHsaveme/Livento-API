package usecase

import (
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
)

func TestFacebookCommentAccessDevelopmentAllowsOnlyTrustedAssetWithProductionFlagFalse(t *testing.T) {
	now := time.Date(2026, time.September, 27, 10, 0, 0, 0, time.UTC)
	policy := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode:                "DEVELOPMENT_TEST",
		AppID:               "app-dev-1",
		Environment:         "development",
		ProductionApproved:  false,
		RequiredPermissions: []string{"pages_read_user_content"},
		DevelopmentAllowlist: []FacebookDevelopmentAsset{{
			TenantID: "tenant-a", ConnectionID: "connection-a", PageID: "page-a", AppID: "app-dev-1", Environment: "development",
		}},
	})
	if err := policy.ConfigurationError(); err != nil {
		t.Fatal(err)
	}

	access := policy.Evaluate(facebookAccessConnection(now), now)
	if !access.Allowed || !access.DevelopmentEligible || access.ProductionApprovalPresent || access.Mode != domain.FacebookCommentAccessModeDevelopmentTest {
		t.Fatalf("development access = %#v", access)
	}
}

func TestFacebookCommentAccessDevelopmentFailsClosedForUnlistedCrossTenantScopesAndTokens(t *testing.T) {
	now := time.Date(2026, time.September, 27, 10, 0, 0, 0, time.UTC)
	policy := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode:                "DEVELOPMENT_TEST",
		AppID:               "app-dev-1",
		Environment:         "development",
		RequiredPermissions: []string{"pages_read_user_content"},
		DevelopmentAllowlist: []FacebookDevelopmentAsset{{
			TenantID: "tenant-a", ConnectionID: "connection-a", PageID: "page-a", AppID: "app-dev-1", Environment: "development",
		}},
	})

	tests := []struct {
		name   string
		mutate func(*domain.PlatformConnection)
		reason string
	}{
		{"unlisted page", func(connection *domain.PlatformConnection) { connection.ExternalAccountID = "page-b" }, "development_asset_not_permitted"},
		{"cross tenant", func(connection *domain.PlatformConnection) { connection.TenantID = "tenant-b" }, "development_asset_not_permitted"},
		{"missing permission", func(connection *domain.PlatformConnection) {
			connection.Metadata["facebook_authorization"] = facebookPermissionEvidence("pages_read_user_content", "declined")
		}, "required_permissions_missing"},
		{"unavailable permission evidence", func(connection *domain.PlatformConnection) { connection.Metadata = map[string]any{} }, "permission_evidence_unavailable"},
		{"expired token", func(connection *domain.PlatformConnection) {
			expiresAt := now.Add(-time.Second)
			connection.TokenExpiresAt = &expiresAt
		}, "token_expired"},
		{"revoked connection", func(connection *domain.PlatformConnection) { connection.Status = domain.ConnectionStatusDisconnected }, "connection_not_active"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			connection := facebookAccessConnection(now)
			tc.mutate(connection)
			access := policy.Evaluate(connection, now)
			if access.Allowed || access.DevelopmentEligible || access.BlockedReason != tc.reason {
				t.Fatalf("access = %#v", access)
			}
		})
	}
}

func TestFacebookCommentAccessProductionRemainsIndependentOfDevelopmentSuccess(t *testing.T) {
	now := time.Date(2026, time.September, 27, 10, 0, 0, 0, time.UTC)
	connection := facebookAccessConnection(now)

	withoutApproval := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode: "PRODUCTION", ProductionApproved: false, RequiredPermissions: []string{"pages_read_user_content"},
	})
	denied := withoutApproval.Evaluate(connection, now)
	if denied.Allowed || denied.BlockedReason != "production_approval_absent" || denied.DevelopmentEligible {
		t.Fatalf("production without approval = %#v", denied)
	}

	approvedFixture := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode: "PRODUCTION", ProductionApproved: true, RequiredPermissions: []string{"pages_read_user_content"},
	})
	allowed := approvedFixture.Evaluate(connection, now)
	if !allowed.Allowed || !allowed.ProductionApprovalPresent || allowed.DevelopmentEligible || allowed.Mode != domain.FacebookCommentAccessModeProduction {
		t.Fatalf("approved production fixture = %#v", allowed)
	}
}

func TestFacebookCommentAccessConfigurationRejectsMalformedOrAmbiguousDevelopmentAllowlist(t *testing.T) {
	if _, err := parseFacebookDevelopmentAllowlist(`[{"tenant_id":"tenant-a","connection_id":"connection-a","page_id":"page-a","app_id":"app-dev-1","environment":"development","mode":"production"}]`); err == nil {
		t.Fatal("unknown allowlist property was accepted")
	}
	policy := NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode: "DEVELOPMENT_TEST", AppID: "app-dev-1", Environment: "development",
		RequiredPermissions: []string{"pages_read_user_content"},
	})
	if policy.ConfigurationError() == nil {
		t.Fatal("empty development allowlist was accepted")
	}
}

func TestFacebookConnectionResponseUsesServerPolicyAndIgnoresClientLikeMetadata(t *testing.T) {
	now := time.Date(2026, time.September, 27, 10, 0, 0, 0, time.UTC)
	connection := facebookAccessConnection(now)
	connection.Metadata["mode"] = "development"
	connection.Metadata["production_approved"] = true
	connection.Metadata["is_test"] = true
	repository := &fakePlatformRepo{connections: []*domain.PlatformConnection{connection}}
	service := NewPlatformOAuthService(repository, []provideroauth.Provider{&accessTokenProvider{platform: domain.PlatformFacebook}}, PlatformOAuthOptions{
		CredentialEncryptionConfigured: true,
		FacebookCommentAccessPolicy: NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
			Mode: "PRODUCTION", ProductionApproved: false, RequiredPermissions: []string{"pages_read_user_content"},
		}),
	}, catalogClock{now: now})

	connections, err := service.ListConnections(t.Context(), "tenant-a", domain.PlatformFacebook)
	if err != nil {
		t.Fatal(err)
	}
	if len(connections) != 1 || connections[0].FacebookCommentAccess == nil {
		t.Fatalf("connections = %#v", connections)
	}
	access := connections[0].FacebookCommentAccess
	if access.Allowed || access.Mode != domain.FacebookCommentAccessModeProduction || access.BlockedReason != "production_approval_absent" {
		t.Fatalf("client-like metadata changed server decision: %#v", access)
	}
}

func facebookAccessConnection(now time.Time) *domain.PlatformConnection {
	return &domain.PlatformConnection{
		ID: "connection-a", TenantID: "tenant-a", Platform: domain.PlatformFacebook,
		ExternalAccountID: "page-a", Status: domain.ConnectionStatusActive,
		Metadata: map[string]any{
			"facebook_authorization": facebookPermissionEvidence("pages_read_user_content", "granted"),
		},
		CreatedAt: now, UpdatedAt: now,
	}
}

func facebookPermissionEvidence(permission, status string) map[string]any {
	return map[string]any{
		"source": "graph_user_permissions", "checked_at": "2026-09-27T10:00:00Z",
		"permissions": map[string]any{permission: status},
	}
}
