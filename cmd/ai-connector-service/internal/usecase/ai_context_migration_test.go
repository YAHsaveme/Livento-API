package usecase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAIContextMigrationCoversProductsViewersAndSnapshots(t *testing.T) {
	sql := readRootMigrationFile(t, "000015_product_user_ai_context.up.sql")

	required := []string{
		"CREATE TABLE product_catalog_items",
		"tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
		"ai_visibility VARCHAR(50) NOT NULL DEFAULT 'summary'",
		"CREATE TABLE product_variants",
		"CREATE TABLE product_inventory_snapshots",
		"CREATE TABLE product_claims",
		"status IN ('draft', 'approved', 'rejected', 'expired', 'archived')",
		"CREATE TABLE stream_session_products",
		"CREATE TABLE viewer_profiles",
		"CREATE TABLE viewer_product_signals",
		"CREATE TABLE ai_context_snapshots",
		"context_hash CHAR(64) NOT NULL",
		"CREATE TABLE ai_context_snapshot_products",
		"ALTER TABLE product_catalog_items ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE viewer_profiles ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE ai_context_snapshots ENABLE ROW LEVEL SECURITY",
	}

	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("migration missing required fragment %q", fragment)
		}
	}
}

func readRootMigrationFile(t *testing.T, filename string) string {
	t.Helper()

	path := filepath.Join("..", "..", "..", "..", "migrations", filename)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}
