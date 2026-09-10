package usecase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModule3MigrationsCoverAIHostsAndVersionedConfigs(t *testing.T) {
	sql := readRootFile(t, "migrations", "000002_ai_hosts.up.sql")

	required := []string{
		"CREATE TABLE ai_hosts",
		"tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
		"name VARCHAR(255) NOT NULL",
		"CREATE INDEX idx_ai_hosts_tenant_id ON ai_hosts (tenant_id)",
		"CREATE TABLE ai_host_configs",
		"ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE CASCADE",
		"tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
		"version INTEGER NOT NULL",
		"status VARCHAR(50) NOT NULL DEFAULT 'draft'",
		"media_profile JSONB NOT NULL DEFAULT '{}'::jsonb",
		"prompt_config JSONB NOT NULL DEFAULT '{}'::jsonb",
		"UNIQUE (ai_host_id, version)",
		"CREATE INDEX idx_ai_host_configs_tenant_id ON ai_host_configs (tenant_id)",
		"CREATE UNIQUE INDEX idx_ai_host_configs_one_active_per_host",
	}

	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("migration missing required fragment %q", fragment)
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
