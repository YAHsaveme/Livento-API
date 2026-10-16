package main

import (
	"os"
	"strings"
	"testing"
)

func TestB6AuditMigrationAddsOnlyBoundedAnalyticsRoutes(t *testing.T) {
	up, err := os.ReadFile("../../migrations/000056_platform_admin_analytics_routes_audit.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("../../migrations/000056_platform_admin_analytics_routes_audit.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	u := string(up)
	d := string(down)
	for _, route := range []string{"analytics-web", "analytics-studio", "analytics-realtime", "analytics-geography", "data-quality"} {
		if !strings.Contains(u, "'"+route+"'") {
			t.Fatalf("up missing %s", route)
		}
	}
	for _, route := range []string{"dashboard", "overview", "users", "revenue", "merchants", "audit-security", "unknown"} {
		if !strings.Contains(d, "'"+route+"'") {
			t.Fatalf("down does not restore %s", route)
		}
	}
	for _, forbidden := range []string{"DELETE FROM", "TRUNCATE", "DROP TABLE", "DROP TRIGGER", "DROP FUNCTION"} {
		if strings.Contains(strings.ToUpper(u), forbidden) || strings.Contains(strings.ToUpper(d), forbidden) {
			t.Fatalf("destructive migration: %s", forbidden)
		}
	}
	if !strings.Contains(u, "interval '366 days'") || !strings.Contains(u, "page_limit BETWEEN 1 AND 100") || !strings.Contains(u, "page_offset BETWEEN 0 AND 10000") {
		t.Fatal("bounded audit window/page checks missing")
	}
}
