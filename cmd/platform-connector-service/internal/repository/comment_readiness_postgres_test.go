package repository

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestDeriveCommentSourceState(t *testing.T) {
	tests := []struct {
		name          string
		linked        bool
		bindingState  string
		companions    int
		wantSource    string
		wantReadiness string
	}{
		{"verified provider", true, domain.LiveCommentBindingActive, 0, domain.CommentSourceProviderAPI, domain.CommentReadinessReady},
		{"provider provisioning", true, domain.LiveCommentBindingDiscovering, 1, domain.CommentSourceProviderAPI, domain.CommentReadinessProvisioning},
		{"provider auth required", true, domain.LiveCommentBindingAuthRequired, 0, domain.CommentSourceProviderAPI, domain.CommentReadinessActionRequired},
		{"companion fallback", false, "", 1, domain.CommentSourceCompanion, domain.CommentReadinessReady},
		{"no source", false, "", 0, domain.CommentSourceUnavailable, domain.CommentReadinessUnavailable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source, readiness := deriveCommentSourceState(test.linked, test.bindingState, test.companions)
			if source != test.wantSource || readiness != test.wantReadiness {
				t.Fatalf("deriveCommentSourceState() = (%q, %q), want (%q, %q)", source, readiness, test.wantSource, test.wantReadiness)
			}
		})
	}
}

func TestCommentReadinessQueryKeepsTenantAndSessionServerScoped(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("comment_readiness_postgres.go"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(content)
	for _, required := range []string{
		"WHERE s.tenant_id = $1 AND s.id = $2",
		"WHERE tenant_id = $1 AND session_id = $2",
		"b.tenant_id = s.tenant_id AND b.session_id = s.id",
		"cs.entitlements_snapshot",
		"publish_status IN ('pending', 'publishing', 'failed')",
		"b.id IS NOT NULL AND b.state NOT IN ('ended', 'disabled', 'failed')",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("comment readiness query missing %q", required)
		}
	}
}
