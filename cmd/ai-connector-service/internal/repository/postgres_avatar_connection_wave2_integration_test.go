package repository

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// Migration 000099: wave-2 providers, kinds and the avatar_params column on real PostgreSQL.

func TestBYOKPostgresWave2ProvidersKindsAndParamsRoundTrip(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	for provider, tc := range map[string]struct {
		avatarID string
		params   map[string]string
	}{
		"beyondpresence": {"a1b2c3d4-e5f6-4789-8abc-def012345678", nil},
		"tavus":          {"r4067604db72", map[string]string{"pal_id": "pb87e71797da"}},
		"anam":           {"anam-avatar-01", map[string]string{"avatar_model": "cara-3.5"}},
		"runway":         {"rw_avatar_01", map[string]string{"kind": "preset"}},
	} {
		c := e.conn(t, e.ownerRepo, tenant, provider)
		got, err := e.ownerRepo.CreateByokAvatar(ctx, tenant, "", domain.NewByokAvatar{ConnectionID: c.ID, AvatarID: tc.avatarID,
			DisplayName: provider, Gender: "female", Language: "vi", SampleLine: "xin chào", AvatarParams: tc.params})
		if err != nil || got.Provider != provider || len(got.AvatarParams) != len(tc.params) {
			t.Fatalf("%s: %+v %v", provider, got, err)
		}
		for k, v := range tc.params {
			if got.AvatarParams[k] != v {
				t.Fatalf("%s param %s: %+v", provider, k, got.AvatarParams)
			}
		}
		if got.AvatarParams == nil {
			t.Fatalf("%s: avatar_params must be an object, never null", provider)
		}
		var kind string
		if err := e.admin.QueryRow(ctx, `SELECT kind FROM avatar_catalog WHERE id = $1`, got.ID).Scan(&kind); err != nil || kind != provider+map[string]string{"beyondpresence": "_avatar", "tavus": "_face", "anam": "_avatar", "runway": "_avatar"}[provider] {
			t.Fatalf("%s kind %q %v", provider, kind, err)
		}
	}
	list, err := e.ownerRepo.ListByokAvatars(ctx, tenant)
	if err != nil || len(list) != 4 {
		t.Fatalf("list: %d %v", len(list), err)
	}
}

func TestBYOKPostgresWave2ParamsShapeCheckAndFrozenWhenInUse(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	c := e.conn(t, e.ownerRepo, tenant, "runway")
	avatar, err := e.ownerRepo.CreateByokAvatar(ctx, tenant, "", domain.NewByokAvatar{ConnectionID: c.ID, AvatarID: "rw_avatar_01", DisplayName: "R",
		Gender: "female", Language: "vi", SampleLine: "x", AvatarParams: map[string]string{"kind": "avatar"}})
	if err != nil {
		t.Fatal(err)
	}
	// Shape CHECK: object, <= 4 keys, string values of a safe pattern (the key whitelist is Go-side).
	for name, bad := range map[string]string{
		"array":      `["a"]`,
		"scalar":     `"a"`,
		"number":     `{"kind": 1}`,
		"nested":     `{"kind": {"a": "b"}}`,
		"space":      `{"kind": "a b"}`,
		"empty":      `{"kind": ""}`,
		"too long":   `{"kind": "` + strings.Repeat("a", 65) + `"}`,
		"five keys":  `{"a":"1","b":"1","c":"1","d":"1","e":"1"}`,
		"quote char": `{"kind": "a\"b"}`,
	} {
		_, err := e.admin.Exec(ctx, `UPDATE avatar_catalog SET avatar_params = $2::jsonb WHERE id = $1`, avatar.ID, bad)
		if pgState(err) != "23514" {
			t.Fatalf("%s: want check violation, got %v", name, err)
		}
	}
	// Platform (non-BYOK) rows cannot carry params.
	if _, err := e.admin.Exec(ctx, `INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, avatar_params)
		VALUES ('wave2-platform-1', 'x', 'female', 'vi', 'lemonslice_agent', 'agent_abcd1234', 'x', 'standard', '{"kind":"avatar"}')`); pgState(err) != "23514" {
		t.Fatalf("platform row with params: %v", err)
	}
	// Another tenant's / provider's kind with a mismatched connection is still refused (FK on the regenerated provider column).
	simli := e.conn(t, e.ownerRepo, tenant, "simli")
	if _, err := e.admin.Exec(ctx, `INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, owner_tenant_id, connection_id)
		VALUES ('wave2-mismatch-1', 'x', 'female', 'vi', 'runway_avatar', 'rw_avatar_02', 'x', 'standard', $1, $2)`, tenant, simli.ID); pgState(err) != "23503" {
		t.Fatalf("runway kind on a simli connection: %v", err)
	}
	// While unused, params can change; once a host configuration references the avatar they are frozen (AV001).
	if got, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{AvatarParams: map[string]string{"kind": "preset"}}); err != nil || got.AvatarParams["kind"] != "preset" {
		t.Fatalf("update params: %+v %v", got, err)
	}
	if got, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{}); err != nil || got.AvatarParams["kind"] != "preset" {
		t.Fatalf("a patch without params must keep them: %+v %v", got, err)
	}
	host, cfg := uuid.NewString(), uuid.NewString()
	e.exec(t, `INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	e.exec(t, `INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status, avatar_catalog_id) VALUES ($1, $2, $3, 1, 'active', $4)`, cfg, host, tenant, avatar.ID)
	if _, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{AvatarParams: map[string]string{"kind": "avatar"}}); !errors.Is(err, domain.ErrBYOKAvatarInUse) {
		t.Fatalf("params of an avatar in use: %v", err)
	}
	// A rename is still fine.
	rename := "R2"
	if got, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{DisplayName: &rename}); err != nil || got.DisplayName != rename {
		t.Fatalf("rename: %+v %v", got, err)
	}
}

func TestBYOKPostgresWave2PlatformCatalogAndLegacyKindsUnchanged(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	var n int
	if err := e.admin.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog WHERE owner_tenant_id IS NULL AND connection_id IS NULL AND provider = 'lemonslice'
		AND avatar_params = '{}'::jsonb AND slug IN ('nhat-anh', 'nu-mac-dinh')`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("seeded platform avatars: %d %v", n, err)
	}
	tenant := e.tenant(t)
	c := e.conn(t, e.ownerRepo, tenant, "simli")
	got, err := e.ownerRepo.CreateByokAvatar(ctx, tenant, "", domain.NewByokAvatar{ConnectionID: c.ID, AvatarID: "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5",
		DisplayName: "S", Gender: "female", Language: "vi", SampleLine: "x"})
	if err != nil || got.Provider != "simli" || got.AvatarParams == nil || len(got.AvatarParams) != 0 {
		t.Fatalf("simli avatar keeps provider and gets {} params: %+v %v", got, err)
	}
	if _, err := e.admin.Exec(ctx, `INSERT INTO tenant_avatar_connections (tenant_id, provider, label, secret_ciphertext, secret_key_id) VALUES ($1, 'heygen', 'x', '\x01', 'k1')`, tenant); pgState(err) != "23514" {
		t.Fatalf("an unknown provider is still refused: %v", err)
	}
}
