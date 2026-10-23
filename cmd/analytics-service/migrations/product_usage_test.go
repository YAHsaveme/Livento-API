package migration

import (
	"strings"
	"testing"
)

// Static migration checks only: ClickHouse execution is required in staging.
func TestProductUsageMigrationPrivacyTTLAndLogicalDedup(t *testing.T) {
	b, err := files.ReadFile("clickhouse/000013_product_usage_events.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(b)
	for _, required := range []string{"CREATE TABLE IF NOT EXISTS product_usage_events", "user_id_hash FixedString(64)", "session_id_hash FixedString(64)", "PARTITION BY toYYYYMM(occurred_at)", "ORDER BY (tenant_id, user_id_hash, event_id)", "TTL expires_at DELETE;"} {
		if !strings.Contains(sql, required) {
			t.Fatalf("missing %s", required)
		}
	}
	for _, forbidden := range []string{"email", "full_name", "user_agent", "ip_address", "{{"} {
		if strings.Contains(sql, forbidden) {
			t.Fatalf("unexpected %s", forbidden)
		}
	}
	depth := 0
	for _, c := range sql {
		if c == '(' {
			depth++
		}
		if c == ')' {
			depth--
		}
		if depth < 0 {
			t.Fatal("unbalanced SQL")
		}
	}
	if depth != 0 {
		t.Fatal("unbalanced SQL")
	}
}
