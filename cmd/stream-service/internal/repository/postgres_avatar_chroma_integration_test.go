package repository

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// chroma_key is read for a platform avatar or the workspace's own, never for another workspace's private one, and
// changing it stays allowed on an avatar a host config already uses (the AV001 guard freezes only provider_ref, kind
// and avatar_params).
func TestAvatarChromaResolverTenancyConstraintAndGuard(t *testing.T) {
	e := newP0Env(t, roleOwner)
	resolver := NewPostgresAvatarChromaResolver(e.db)

	otherTenant := uuid.NewString()
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'O', $2, $3)`, otherTenant, "t-"+otherTenant, e.user)
	row := func(owner any, key any) string {
		id := uuid.NewString()
		e.exec(`INSERT INTO avatar_catalog (id, slug, display_name, gender, language, kind, provider_ref, sample_line, tier, owner_tenant_id, chroma_key)
			VALUES ($1, $2, 'x', 'male', 'vi', 'lemonslice_agent', 'agent_0123456789abcdef', 'hi', 'standard', $3, $4)`,
			id, "t-"+id[:12], owner, key)
		return id
	}
	platformKeyed, platformPlain := row(nil, "#00ff00"), row(nil, nil)
	ownKeyed, foreignKeyed := row(e.tenant, "#00B140"), row(otherTenant, "#00FF00")

	for name, tc := range map[string]struct {
		avatar, want string
	}{
		"platform avatar with a key":      {platformKeyed, "#00ff00"},
		"platform avatar without a key":   {platformPlain, ""},
		"workspace's own private avatar":  {ownKeyed, "#00B140"},
		"another workspace's private one": {foreignKeyed, ""},
		"unknown avatar":                  {uuid.NewString(), ""},
	} {
		got, err := resolver.ChromaKey(t.Context(), e.tenant, tc.avatar)
		if err != nil || got != tc.want {
			t.Errorf("%s: key = %q, err = %v, want %q", name, got, err, tc.want)
		}
	}
	if _, err := resolver.ChromaKey(t.Context(), e.tenant, "not-a-uuid"); err == nil {
		t.Error("a malformed avatar id must be an error (the caller then keeps the plain video)")
	}

	for _, bad := range []string{"green", "#0f0", "#GGGGGG", "00FF00", "#00FF00 "} {
		if _, err := e.db.Exec(t.Context(), `UPDATE avatar_catalog SET chroma_key = $2 WHERE id = $1`, platformPlain, bad); err == nil {
			t.Errorf("chroma_key %q must be rejected by the check constraint", bad)
		}
	}

	e.exec(`UPDATE ai_host_configs SET avatar_catalog_id = $1 WHERE id = $2`, platformKeyed, e.config)
	if _, err := e.db.Exec(t.Context(), `UPDATE avatar_catalog SET chroma_key = '#112233' WHERE id = $1`, platformKeyed); err != nil {
		t.Fatalf("chroma_key of a referenced avatar must stay editable: %v", err)
	}
	if got, err := resolver.ChromaKey(t.Context(), e.tenant, platformKeyed); err != nil || got != "#112233" {
		t.Fatalf("after the edit: key = %q, err = %v", got, err)
	}
	var pgErr *pgconn.PgError
	if _, err := e.db.Exec(t.Context(), `UPDATE avatar_catalog SET provider_ref = 'agent_fedcba9876543210' WHERE id = $1`, platformKeyed); !errors.As(err, &pgErr) || pgErr.Code != "AV001" {
		t.Fatalf("provider_ref of a referenced avatar must stay frozen (AV001), got %v", err)
	}
}
