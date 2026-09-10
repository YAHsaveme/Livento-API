package usecase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBudgetMigrationContainsGovernanceInvariants(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "migrations", "000016_budget_policy.up.sql")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read budget migration: %v", err)
	}
	sql := string(content)
	required := []string{
		"CREATE TABLE budget_policies",
		"CREATE TABLE budget_decisions",
		"CREATE TABLE budget_reservations",
		"CREATE TABLE budget_cost_events",
		"UNIQUE (tenant_id, cost_idempotency_key)",
		"UNIQUE (tenant_id, request_id)",
		"action IN ('allow', 'downgrade', 'lock')",
		"status IN ('active', 'committed', 'released', 'expired')",
		"ALTER TABLE budget_policies ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE budget_decisions ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE budget_reservations ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE budget_cost_events ENABLE ROW LEVEL SECURITY",
		"trg_budget_decisions_no_update",
		"trg_budget_cost_events_no_update",
		"trg_tenants_default_budget_policy",
	}
	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("budget migration missing %q", fragment)
		}
	}
}
