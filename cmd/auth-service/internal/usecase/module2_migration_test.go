package usecase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModule2AuthMigrationsCoverUsersAndRefreshTokens(t *testing.T) {
	sql := readRootFile(t, "migrations", "000001_core_auth_tenant.up.sql")

	required := []string{
		"CREATE TABLE users",
		"email VARCHAR(255) UNIQUE NOT NULL",
		"password_hash VARCHAR(255)",
		"google_id VARCHAR(255) UNIQUE",
		"is_active BOOLEAN NOT NULL DEFAULT TRUE",
		"CREATE INDEX idx_users_email ON users (email)",
		"CREATE TABLE refresh_tokens",
		"user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE",
		"revoked BOOLEAN NOT NULL DEFAULT FALSE",
		"expires_at TIMESTAMP WITH TIME ZONE NOT NULL",
		"CREATE INDEX idx_refresh_tokens_user_id ON refresh_tokens (user_id)",
		"CREATE TABLE tenants",
		"config JSONB NOT NULL DEFAULT",
		"CREATE TABLE tenant_members",
		"CREATE TABLE api_keys",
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
