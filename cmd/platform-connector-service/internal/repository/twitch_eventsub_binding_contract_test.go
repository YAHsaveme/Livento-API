package repository

import (
	"github.com/livento/livento/pkg/testsource"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTwitchEventSubMigrationAndRepositoryRequireExactServerOwnedBinding(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..", "..", "..")
	migration, err := os.ReadFile(filepath.Join(repositoryRoot, "migrations", "000034_twitch_eventsub_live_binding.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := testsource.ReadGroup(filepath.Join("live_comment_binding_postgres.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"provider_subscription_id VARCHAR(255)",
		"provider_subscription_verified_at TIMESTAMP WITH TIME ZONE",
		"UNIQUE (platform, provider_subscription_id)",
		"idx_platform_live_comment_bindings_twitch_active_connection",
		"provider_subscription_verified_at IS NOT NULL",
	} {
		if !strings.Contains(string(migration), required) {
			t.Errorf("migration missing exact binding guard %q", required)
		}
	}
	for _, required := range []string{
		"provider_subscription_id = $2",
		"provider_subscription_type = $3",
		"external_account_id = $4",
		"ResolveProviderCommentBinding",
		"ConfirmProviderSubscription",
		"PARTITION BY s.tenant_id, s.platform_connection_id",
	} {
		if !strings.Contains(string(source), required) {
			t.Errorf("repository missing exact callback binding guard %q", required)
		}
	}
}
