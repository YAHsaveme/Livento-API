package repository

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// A cast member may carry the merchant's own avatar and voice; the insert refuses an avatar the workspace may not use.
func TestReplaceSessionCastValidatesAndStoresAvatarAndVoice(t *testing.T) {
	e := newP0Env(t, roleOwner)
	repo := &postgresStreamRepo{db: e.db}

	var connection string
	if err := e.db.QueryRow(t.Context(), `SELECT id FROM platform_connections WHERE tenant_id = $1`, e.tenant).Scan(&connection); err != nil {
		t.Fatal(err)
	}
	session := uuid.NewString()
	e.exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id, status, scheduled_start_at)
		VALUES ($1, $2, $3, $4, 'cast-avatar', 'facebook', 'page', $5, 'draft', now() + interval '1 hour')`, session, e.tenant, e.host, e.config, connection)

	var seeded string
	if err := e.db.QueryRow(t.Context(), `SELECT id FROM avatar_catalog WHERE slug = 'nhat-anh'`).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	catalogRow := func(status string, owner any, minPlan any) string {
		id := uuid.NewString()
		e.exec(`INSERT INTO avatar_catalog (id, slug, display_name, gender, language, kind, provider_ref, sample_line, tier, status, owner_tenant_id, min_plan_code)
			VALUES ($1, $2, 'x', 'male', 'vi', 'lemonslice_agent', 'agent_0123456789abcdef', 'hi', 'standard', $3, $4, $5)`,
			id, "t-"+id[:12], status, owner, minPlan)
		return id
	}
	otherTenant := uuid.NewString()
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'O', $2, $3)`, otherTenant, "t-"+otherTenant, e.user)

	member := func(avatar, voice string) []domain.StreamCastMember {
		now := time.Now().UTC()
		return []domain.StreamCastMember{{
			ID: uuid.NewString(), TenantID: e.tenant, StreamSessionID: session, AIHostID: e.host, AIHostConfigID: e.config,
			AvatarCatalogID: avatar, VoiceID: voice, Role: domain.StreamCastRolePrimary, Position: 0, CreatedAt: now, UpdatedAt: now,
		}}
	}
	replace := func(avatar, voice string) error {
		_, err := repo.ReplaceSessionCast(t.Context(), e.tenant, session, e.user, member(avatar, voice), time.Now().UTC())
		return err
	}

	if err := replace(seeded, "Trúc Ly"); err != nil {
		t.Fatalf("a platform avatar must be accepted: %v", err)
	}
	cast, err := repo.ListSessionCast(t.Context(), e.tenant, session)
	if err != nil || len(cast) != 1 || cast[0].AvatarCatalogID != seeded || cast[0].VoiceID != "Trúc Ly" {
		t.Fatalf("stored cast = %#v err = %v", cast, err)
	}
	previous, err := repo.ReplaceSessionCast(t.Context(), e.tenant, session, e.user, member("", ""), time.Now().UTC())
	if err != nil {
		t.Fatalf("no choice must stay valid: %v", err)
	}
	if len(previous) != 1 || previous[0].AvatarCatalogID != seeded {
		t.Fatalf("the replaced cast must be returned for the audit event: %#v", previous)
	}
	cast, _ = repo.ListSessionCast(t.Context(), e.tenant, session)
	if cast[0].AvatarCatalogID != "" || cast[0].VoiceID != "" {
		t.Fatalf("an empty choice must read back empty: %#v", cast[0])
	}
	if err := replace(catalogRow("active", e.tenant, nil), ""); err != nil {
		t.Fatalf("the workspace's own private avatar must be accepted: %v", err)
	}
	for name, id := range map[string]string{
		"unknown":          uuid.NewString(),
		"hidden":           catalogRow("hidden", nil, nil),
		"retired":          catalogRow("retired", nil, nil),
		"another tenant's": catalogRow("active", otherTenant, nil),
		"plan not reached": catalogRow("active", nil, "no_such_plan"),
	} {
		if err := replace(id, ""); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s avatar: err = %v, want a validation error", name, err)
		}
	}
}
