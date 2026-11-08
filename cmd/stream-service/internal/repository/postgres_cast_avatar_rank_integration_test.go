package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Plan catalog v2 (000100/000101): choosing a catalog avatar for a session cast follows the same eligibility rank as the
// picker: img10/vid3/combo-pro rank like `month`, never like `year`. Uses LIVENTO_P010_TEST_DATABASE_URL with a superuser
// (fixtures only; ReplaceSessionCast sets its own tenant context).
func TestReplaceSessionCastAvatarPlanFollowsEligibilityRank(t *testing.T) {
	db, err := pgxpool.New(t.Context(), p0TestURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%q: %v", sql, err)
		}
	}
	user := uuid.NewString()
	exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@rank.test")
	avatar := func(min string) string {
		id := uuid.NewString()
		exec(`INSERT INTO avatar_catalog (id, slug, display_name, gender, language, kind, provider_ref, sample_line, tier, status, min_plan_code)
			VALUES ($1, $2, 'x', 'female', 'vi', 'lemonslice_agent', 'agent_0123456789abcdef', 'hi', 'standard', 'active', $3)`, id, "rk-"+id[:12], min)
		t.Cleanup(func() {
			_, _ = db.Exec(ctx, `DELETE FROM stream_session_cast_members WHERE avatar_catalog_id = $1`, id)
			_, _ = db.Exec(ctx, `DELETE FROM avatar_catalog WHERE id = $1`, id)
		})
		return id
	}
	month, year := avatar("month"), avatar("year")
	repo := &postgresStreamRepo{db: db}
	for _, tc := range []struct {
		plan        string
		month, year bool
	}{{"img10", true, false}, {"vid3", true, false}, {"combo-pro", true, false}, {"month", true, false}, {"year", true, true}, {"day", false, false}} {
		tenant, host, config, session, connection := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, user)
		exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'h')`, host, tenant)
		exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
		exec(`INSERT INTO platform_connections (id, tenant_id, platform, external_account_id, account_name, status) VALUES ($1, $2, 'facebook', 'page', 'P', 'active')`, connection, tenant)
		exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id, status, scheduled_start_at)
			VALUES ($1, $2, $3, $4, 'rank', 'facebook', 'page', $5, 'draft', now() + interval '1 hour')`, session, tenant, host, config, connection)
		exec(`INSERT INTO customer_subscriptions (tenant_id, plan_id, status, provider, current_period_start, current_period_end)
			SELECT $1, id, 'active', 'test', CURRENT_TIMESTAMP - interval '1 day', CURRENT_TIMESTAMP + interval '29 days' FROM service_plans WHERE code = $2`, tenant, tc.plan)
		for id, want := range map[string]bool{month: tc.month, year: tc.year} {
			now := time.Now().UTC()
			_, err := repo.ReplaceSessionCast(ctx, tenant, session, user, []domain.StreamCastMember{{
				ID: uuid.NewString(), TenantID: tenant, StreamSessionID: session, AIHostID: host, AIHostConfigID: config,
				AvatarCatalogID: id, Role: domain.StreamCastRolePrimary, Position: 0, CreatedAt: now, UpdatedAt: now,
			}}, now)
			if (err == nil) != want {
				t.Fatalf("%s: accepted=%v err=%v want accepted=%v", tc.plan, err == nil, err, want)
			}
		}
	}
}
