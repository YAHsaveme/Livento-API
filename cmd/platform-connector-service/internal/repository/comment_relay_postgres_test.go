package repository

import (
	"os"
	"strings"
	"testing"
)

func TestCommentRelayMigrationStoresOnlyDigestAndEnforcesTenantIsolation(t *testing.T) {
	content, err := os.ReadFile("../../../../migrations/000032_platform_comment_relay_grants.up.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	migration := string(content)
	for _, required := range []string{
		"token_hash CHAR(64) NOT NULL",
		"platform_comment_relay_grants_token_hash_unique UNIQUE (token_hash)",
		"CHECK (token_hash ~ '^[0-9a-f]{64}$')",
		"FOREIGN KEY (tenant_id, session_id)",
		"ENABLE ROW LEVEL SECURITY",
		"WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)",
	} {
		if !strings.Contains(migration, required) {
			t.Fatalf("migration is missing %q", required)
		}
	}
	for _, forbidden := range []string{"raw_token", "access_token", "secret VARCHAR", "secret TEXT"} {
		if strings.Contains(migration, forbidden) {
			t.Fatalf("migration must not persist relay plaintext credentials: found %q", forbidden)
		}
	}
}
