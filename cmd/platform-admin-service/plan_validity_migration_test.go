package main

import (
	"os"
	"strings"
	"testing"
)

// validatePlan accepts day plans up to 365 days, so the DB check must too (000024 capped billing_period_count at 36).
func TestPlanValidityMigrationAllows365Days(t *testing.T) {
	up, err := os.ReadFile("../../migrations/000115_plan_validity_up_to_365.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("../../migrations/000115_plan_validity_up_to_365.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	u, d := string(up), string(down)
	for _, want := range []string{"DROP CONSTRAINT IF EXISTS service_plans_billing_period_check", "BETWEEN 1 AND 365", "'trial', 'day', 'month'"} {
		if !strings.Contains(u, want) {
			t.Fatalf("up missing %q", want)
		}
	}
	if !strings.Contains(d, "BETWEEN 1 AND 36") || !strings.Contains(d, "NOT VALID") {
		t.Fatal("down must restore 1..36 as NOT VALID so existing 37..365 rows do not block the rollback")
	}
}
