package usecase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModule2TenantMigrationsCoverWorkspaceMembershipAndConfig(t *testing.T) {
	coreSQL := readRootFile(t, "migrations", "000001_core_auth_tenant.up.sql")

	requiredFragments := []string{
		"CREATE TABLE tenants",
		"name VARCHAR(255) NOT NULL",
		"slug VARCHAR(255) UNIQUE NOT NULL",
		"created_by UUID NOT NULL REFERENCES users(id)",
		"config JSONB NOT NULL DEFAULT",
		"max_active_jobs",
		"monthly_budget_usd",
		"CREATE INDEX idx_tenants_slug ON tenants (slug)",
		"CREATE TABLE tenant_members",
		"tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
		"user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE",
		"role VARCHAR(50) NOT NULL DEFAULT 'member'",
		"UNIQUE (tenant_id, user_id)",
		"CREATE INDEX idx_tenant_members_user_id ON tenant_members (user_id)",
		"CREATE INDEX idx_tenant_members_tenant_id ON tenant_members (tenant_id)",
	}
	for _, fragment := range requiredFragments {
		if !strings.Contains(coreSQL, fragment) {
			t.Fatalf("core migration missing required fragment %q", fragment)
		}
	}
}

func readRootFile(t *testing.T, parts ...string) string {
	t.Helper()

	path := filepath.Join(append([]string{"..", "..", "..", ".."}, parts...)...)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}
