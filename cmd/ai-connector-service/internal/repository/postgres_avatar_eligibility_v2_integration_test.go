package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Plan catalog v2 (migrations 000100/000101): the new packs rank like `month` for avatar eligibility whatever their
// display sort_order is, and never qualify for a year-restricted avatar. Uses LIVENTO_019_TEST_DATABASE_URL (superuser).
func TestAvatarEligibilityRankOfPlanCatalogV2(t *testing.T) {
	db := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 1)
	ctx := context.Background()
	repo := NewPostgresAIRuntimeControlRepository(db)
	suffix := uuid.NewString()[:8]
	monthSlug, yearSlug := "elig-month-"+suffix, "elig-year-"+suffix
	for slug, min := range map[string]string{monthSlug: "month", yearSlug: "year"} {
		if _, err := db.Exec(ctx, `INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, status, min_plan_code)
			VALUES ($1, $1, 'female', 'vi', 'lemonslice_agent', 'agent_x', 'xin chao', 'standard', 'active', $2)`, slug, min); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = db.Exec(ctx, `DELETE FROM avatar_catalog WHERE slug IN ($1, $2)`, monthSlug, yearSlug) })

	owner := uuid.NewString()
	if _, err := db.Exec(ctx, `INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, owner, owner+"@example.test"); err != nil {
		t.Fatal(err)
	}
	eligible := func(plan string) map[string]bool {
		t.Helper()
		tenant := uuid.NewString()
		if _, err := db.Exec(ctx, `INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, owner); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO customer_subscriptions (tenant_id, plan_id, status, provider, current_period_start, current_period_end)
			SELECT $1, id, 'active', 'test', CURRENT_TIMESTAMP - interval '1 day', CURRENT_TIMESTAMP + interval '29 days' FROM service_plans WHERE code = $2`, tenant, plan); err != nil {
			t.Fatal(err)
		}
		rows, err := repo.ListVisibleAvatarCatalog(ctx, tenant)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, r := range rows {
			out[r.Slug] = r.Eligible
		}
		return out
	}
	for _, tc := range []struct {
		plan        string
		month, year bool
	}{
		{"img10", true, false}, {"vid3", true, false}, {"combo-pro", true, false}, // new packs rank as month
		{"month", true, false}, {"quarter", true, false}, {"year", true, true}, {"day", false, false}, // legacy ranks unchanged
	} {
		got := eligible(tc.plan)
		if got[monthSlug] != tc.month || got[yearSlug] != tc.year {
			t.Fatalf("%s: month-minimum=%v year-minimum=%v, want %v %v", tc.plan, got[monthSlug], got[yearSlug], tc.month, tc.year)
		}
	}
}
