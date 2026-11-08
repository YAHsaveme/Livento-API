package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Plan catalog v2 (000100/000101): the new packs rank like `month` for the avatar plan rule, never like `year`.
// Same PRODUCT_TEST_DATABASE_URL harness as the product tests (superuser fixtures, full migration chain).
func TestAvatarCatalogSelectableUsesEligibilityRank(t *testing.T) {
	db := productTestDB(t)
	ctx := context.Background()
	repo := NewPostgresAIHostRepository(db).(*postgresAIHostRepo)
	var user string
	if err := db.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES (gen_random_uuid()::text || '@test.local', 'x') RETURNING id::text`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	avatar := func(min string) string {
		id := uuid.NewString()
		if _, err := db.Exec(ctx, `INSERT INTO avatar_catalog (id, slug, display_name, gender, language, kind, provider_ref, sample_line, tier, status, min_plan_code)
			VALUES ($1, $2, 'x', 'female', 'vi', 'lemonslice_agent', 'agent_x', 'hi', 'standard', 'active', $3)`, id, "elig-"+id[:12], min); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = db.Exec(ctx, `DELETE FROM avatar_catalog WHERE id = $1`, id) })
		return id
	}
	month, year := avatar("month"), avatar("year")
	for _, tc := range []struct {
		plan        string
		month, year bool
	}{{"img10", true, false}, {"vid3", true, false}, {"combo-pro", true, false}, {"month", true, false}, {"year", true, true}, {"day", false, false}} {
		var tenant string
		if err := db.QueryRow(ctx, `INSERT INTO tenants (name, slug, created_by) VALUES ('t', gen_random_uuid()::text, $1) RETURNING id::text`, user).Scan(&tenant); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO customer_subscriptions (tenant_id, plan_id, status, provider, current_period_start, current_period_end)
			SELECT $1, id, 'active', 'test', CURRENT_TIMESTAMP - interval '1 day', CURRENT_TIMESTAMP + interval '29 days' FROM service_plans WHERE code = $2`, tenant, tc.plan); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]bool{month: tc.month, year: tc.year} {
			if _, ok, err := repo.AvatarCatalogSelectable(ctx, tenant, id); err != nil || ok != want {
				t.Fatalf("%s: selectable=%v err=%v want %v", tc.plan, ok, err, want)
			}
		}
	}
}
