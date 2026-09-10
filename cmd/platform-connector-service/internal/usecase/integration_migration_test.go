package usecase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMultiPlatformMigrationRemovesHardCodedAllowlists(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "migrations", "000017_multi_platform_integrations.up.sql")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read multi-platform migration: %v", err)
	}
	sql := string(content)
	required := []string{
		"stream_sessions_platform_check",
		"platform_connections_platform_check",
		"platform_webhook_events_platform_check",
		"platform_trade_orders_platform_check",
		"stream_chat_events_platform_check",
		"moderation_queue_items_platform_check",
		"viewer_profiles_platform_check",
		"^[a-z][a-z0-9_]{0,49}$",
	}
	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("migration missing %q", fragment)
		}
	}
}
