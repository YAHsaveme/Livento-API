package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// BYOK avatar (000098) against a real, disposable PostgreSQL with the full migration chain
// (scripts/test-byok-avatar-postgres.sh):
//
//	LIVENTO_BYOK_TEST_DATABASE_URL      superuser = the owner's view: seeds, inspects, and runs the avatar_catalog statements
//	                                    exactly like the production service role (which owns the tables)
//	LIVENTO_BYOK_TEST_APP_DATABASE_URL  NOSUPERUSER NOBYPASSRLS, NOT the owner: the connection table must work under RLS
const byokFakeSecret = "TOPSECRET-ciphertext-stand-in"

func byokPool(t *testing.T, key string) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skipf("set %s for the BYOK avatar suite", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || !strings.HasPrefix(parsed.Path, "/livento_byok_") {
		t.Fatalf("%s must point at a loopback livento_byok_* database", key)
	}
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 16
	db, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

type byokEnv struct {
	admin, app *pgxpool.Pool
	appRepo    domain.AvatarConnectionRepository // restricted role: connection table only
	ownerRepo  domain.AvatarConnectionRepository // owner: also writes avatar_catalog
}

func byokSetup(t *testing.T) byokEnv {
	t.Helper()
	admin := byokPool(t, "LIVENTO_BYOK_TEST_DATABASE_URL")
	app := byokPool(t, "LIVENTO_BYOK_TEST_APP_DATABASE_URL")
	requireUnprivileged(t, app)
	var owner bool
	if err := app.QueryRow(context.Background(), `SELECT pg_get_userbyid(relowner) = current_user FROM pg_class WHERE oid = 'public.tenant_avatar_connections'::regclass`).Scan(&owner); err != nil || owner {
		t.Fatalf("the app role must not own the tables (owner=%v err=%v): RLS would be bypassed", owner, err)
	}
	return byokEnv{admin: admin, app: app, appRepo: NewPostgresAvatarConnectionRepository(app), ownerRepo: NewPostgresAvatarConnectionRepository(admin)}
}

func (e byokEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (e byokEnv) tenant(t *testing.T) string {
	t.Helper()
	id, owner := uuid.NewString(), uuid.NewString()
	e.exec(t, `INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@byok.test")
	e.exec(t, `INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, id, "t-"+id, owner)
	return id
}

func (e byokEnv) conn(t *testing.T, repo domain.AvatarConnectionRepository, tenant, provider string) *domain.AvatarConnection {
	t.Helper()
	c := &domain.AvatarConnection{ID: uuid.NewString(), Provider: provider, Label: "Kết nối", SecretHint: "1234"}
	if err := repo.CreateAvatarConnection(context.Background(), tenant, "", c, []byte(byokFakeSecret), "k1"); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	return c
}

func pgState(err error) string { return pgCode(err) }

func TestBYOKPostgresRowLevelSecurityIsolatesTenants(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	a, b := e.tenant(t), e.tenant(t)
	ca := e.conn(t, e.appRepo, a, "simli")
	cb := e.conn(t, e.appRepo, b, "lemonslice")

	listA, err := e.appRepo.ListAvatarConnections(ctx, a)
	if err != nil || len(listA) != 1 || listA[0].ID != ca.ID {
		t.Fatalf("tenant A list: %v %v", listA, err)
	}
	if _, err := e.appRepo.GetAvatarConnectionSecret(ctx, a, cb.ID); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("tenant A reading tenant B's secret: %v", err)
	}
	if _, err := e.appRepo.DeleteAvatarConnection(ctx, a, "", cb.ID); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("tenant A deleting tenant B's connection: %v", err)
	}
	// Below the repository: the restricted role itself sees nothing without a tenant, and only its own with one.
	var n int
	if err := e.app.QueryRow(ctx, `SELECT count(*) FROM tenant_avatar_connections`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("no tenant set: %d rows visible (%v)", n, err)
	}
	tx, err := e.app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, a); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenant_avatar_connections`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tenant A scope: %d rows (%v)", n, err)
	}
	// Writing a row for another tenant is refused by the policy, not by application code.
	_, err = tx.Exec(ctx, `INSERT INTO tenant_avatar_connections (tenant_id, provider, label, secret_ciphertext, secret_key_id) VALUES ($1, 'simli', 'x', '\x01', 'k1')`, b)
	if err == nil || pgState(err) != "42501" {
		t.Fatalf("cross-tenant insert must violate row security (42501), got %v", err)
	}
}

func TestBYOKPostgresMaxFiveLiveConnections(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	// 8 parallel creates: the database lets exactly 5 through.
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited := 0, 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := &domain.AvatarConnection{ID: uuid.NewString(), Provider: "simli", Label: "x", SecretHint: "1234"}
			err := e.appRepo.CreateAvatarConnection(ctx, tenant, "", c, []byte(byokFakeSecret), "k1")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, domain.ErrAvatarConnectionLimit):
				limited++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 5 || limited != 3 {
		t.Fatalf("ok=%d limited=%d, want 5 and 3", ok, limited)
	}
	list, _ := e.appRepo.ListAvatarConnections(ctx, tenant)
	if len(list) != 5 {
		t.Fatalf("live connections = %d", len(list))
	}
	// A deleted connection frees a slot; another tenant is independent.
	if _, err := e.appRepo.DeleteAvatarConnection(ctx, tenant, "", list[0].ID); err != nil {
		t.Fatal(err)
	}
	e.conn(t, e.appRepo, tenant, "lemonslice")
	e.conn(t, e.appRepo, e.tenant(t), "simli")
	if err := e.appRepo.CreateAvatarConnection(ctx, tenant, "", &domain.AvatarConnection{ID: uuid.NewString(), Provider: "simli", Label: "x"}, []byte("c"), "k1"); !errors.Is(err, domain.ErrAvatarConnectionLimit) {
		t.Fatalf("sixth live connection: %v", err)
	}
}

func TestBYOKPostgresSoftDeleteWipesCiphertext(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	c := e.conn(t, e.appRepo, tenant, "simli")
	sec, err := e.appRepo.GetAvatarConnectionSecret(ctx, tenant, c.ID)
	if err != nil || string(sec.Ciphertext) != byokFakeSecret || sec.KeyID != "k1" {
		t.Fatalf("secret read: %v", err)
	}
	// The client-safe reads never touch the secret columns.
	if got, err := e.appRepo.GetAvatarConnection(ctx, tenant, c.ID); err != nil || got.SecretHint != "1234" {
		t.Fatalf("get: %v", err)
	}
	if _, err := e.appRepo.DeleteAvatarConnection(ctx, tenant, "", c.ID); err != nil {
		t.Fatal(err)
	}
	var ct []byte
	var keyID *string
	var hint, status string
	var deleted bool
	if err := e.admin.QueryRow(ctx, `SELECT secret_ciphertext, secret_key_id, secret_hint, status, deleted_at IS NOT NULL FROM tenant_avatar_connections WHERE id = $1`, c.ID).Scan(&ct, &keyID, &hint, &status, &deleted); err != nil {
		t.Fatal(err)
	}
	if ct != nil || keyID != nil || hint != "" || status != "revoked" || !deleted {
		t.Fatalf("delete must wipe: ct=%v key=%v hint=%q status=%s deleted=%v", ct, keyID, hint, status, deleted)
	}
	if _, err := e.appRepo.GetAvatarConnectionSecret(ctx, tenant, c.ID); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("deleted secret must not be readable: %v", err)
	}
	// The database refuses a soft delete that keeps the secret, and a live row without one.
	d := e.conn(t, e.appRepo, tenant, "simli")
	if _, err := e.admin.Exec(ctx, `UPDATE tenant_avatar_connections SET deleted_at = now(), status = 'revoked' WHERE id = $1`, d.ID); pgState(err) != "23514" {
		t.Fatalf("delete without wiping must violate a CHECK, got %v", err)
	}
	if _, err := e.admin.Exec(ctx, `UPDATE tenant_avatar_connections SET secret_ciphertext = NULL, secret_key_id = NULL WHERE id = $1`, d.ID); pgState(err) != "23514" {
		t.Fatalf("a live row without a secret must violate a CHECK, got %v", err)
	}
}

func TestBYOKPostgresAvatarReferencesOnlySameTenantSameProvider(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	a, b := e.tenant(t), e.tenant(t)
	simliA := e.conn(t, e.ownerRepo, a, "simli")
	simliB := e.conn(t, e.ownerRepo, b, "simli")
	lemonA := e.conn(t, e.ownerRepo, a, "lemonslice")
	face := "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5"

	avatar, err := e.ownerRepo.CreateByokAvatar(ctx, a, "", domain.NewByokAvatar{ConnectionID: simliA.ID, AvatarID: face, DisplayName: "Cô Lan", Gender: "female", Language: "vi", SampleLine: "xin chào"})
	if err != nil || avatar.Provider != "simli" || avatar.ConnectionID != simliA.ID || !avatar.Available || avatar.Status != "active" {
		t.Fatalf("create avatar: %+v %v", avatar, err)
	}
	// Through the repository: another tenant's connection is simply not found.
	if _, err := e.ownerRepo.CreateByokAvatar(ctx, b, "", domain.NewByokAvatar{ConnectionID: simliA.ID, AvatarID: face, DisplayName: "x", Gender: "female", Language: "vi", SampleLine: "x"}); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("cross-tenant connection: %v", err)
	}
	// Below the repository, straight SQL cannot cheat either: the composite foreign key and the CHECKs refuse it.
	insert := `INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, owner_tenant_id, connection_id)
		VALUES ($1, 'x', 'female', 'vi', $2, 'ref-1234', 'x', 'standard', $3, $4)`
	for name, tc := range map[string]struct {
		kind, owner, conn, want string
	}{
		"other tenant's connection": {"simli_face", b, simliA.ID, "23503"},
		"provider mismatch":         {"lemonslice_agent", a, simliA.ID, "23503"}, // simli connection, lemonslice kind
		"bithuman on a simli key":   {"bithuman_agent", a, simliA.ID, "23503"},
		"simli without connection":  {"simli_face", a, "", "23514"},
	} {
		var conn any = tc.conn
		if tc.conn == "" {
			conn = nil
		}
		_, err := e.admin.Exec(ctx, insert, "byok-test-"+uuid.NewString()[:8], tc.kind, tc.owner, conn)
		if pgState(err) != tc.want {
			t.Fatalf("%s: want %s, got %v", name, tc.want, err)
		}
	}
	if _, err := e.admin.Exec(ctx, `INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, owner_tenant_id, connection_id)
		VALUES ('byok-nolord-1', 'x', 'female', 'vi', 'lemonslice_agent', 'agent_abcd1234', 'x', 'standard', NULL, $1)`, lemonA.ID); pgState(err) != "23514" {
		t.Fatalf("a platform row cannot carry a connection: %v", err)
	}
	if _, err := e.admin.Exec(ctx, `INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, owner_tenant_id)
		VALUES ('byok-bad-kind', 'x', 'female', 'vi', 'heygen_avatar', 'ref', 'x', 'standard', NULL)`); pgState(err) != "23514" {
		t.Fatalf("unknown kind: %v", err)
	}
	// A tenant's own LemonSlice account works the same way (kind lemonslice_agent + connection).
	if _, err := e.ownerRepo.CreateByokAvatar(ctx, a, "", domain.NewByokAvatar{ConnectionID: lemonA.ID, AvatarID: "agent_abcd1234", DisplayName: "L", Gender: "male", Language: "vi", SampleLine: "x"}); err != nil {
		t.Fatalf("own lemonslice avatar: %v", err)
	}
	// The same provider avatar id twice in one workspace is a duplicate; another workspace may register it.
	if _, err := e.ownerRepo.CreateByokAvatar(ctx, a, "", domain.NewByokAvatar{ConnectionID: simliA.ID, AvatarID: face, DisplayName: "dup", Gender: "female", Language: "vi", SampleLine: "x"}); !errors.Is(err, domain.ErrBYOKAvatarDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := e.ownerRepo.CreateByokAvatar(ctx, b, "", domain.NewByokAvatar{ConnectionID: simliB.ID, AvatarID: face, DisplayName: "b", Gender: "female", Language: "vi", SampleLine: "x"}); err != nil {
		t.Fatalf("another workspace may use the same face id: %v", err)
	}
	// Update: re-pointing to another tenant's connection is refused.
	other := simliB.ID
	if _, err := e.ownerRepo.UpdateByokAvatar(ctx, a, "", avatar.ID, domain.ByokAvatarPatch{ConnectionID: &other}); !errors.Is(err, domain.ErrAvatarConnectionNotFound) {
		t.Fatalf("update to a foreign connection: %v", err)
	}
	// Tenant B cannot touch tenant A's avatar.
	name := "hijack"
	if _, err := e.ownerRepo.UpdateByokAvatar(ctx, b, "", avatar.ID, domain.ByokAvatarPatch{DisplayName: &name}); !errors.Is(err, domain.ErrBYOKAvatarNotFound) {
		t.Fatalf("cross-tenant update: %v", err)
	}
	if err := e.ownerRepo.RetireByokAvatar(ctx, b, "", avatar.ID); !errors.Is(err, domain.ErrBYOKAvatarNotFound) {
		t.Fatalf("cross-tenant retire: %v", err)
	}
}

func TestBYOKPostgresDeleteHidesAvatarsAndInUseGuard(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	c1 := e.conn(t, e.ownerRepo, tenant, "simli")
	c2 := e.conn(t, e.ownerRepo, tenant, "simli")
	face := "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5"
	avatar, err := e.ownerRepo.CreateByokAvatar(ctx, tenant, "", domain.NewByokAvatar{ConnectionID: c1.ID, AvatarID: face, DisplayName: "A", Gender: "female", Language: "vi", SampleLine: "x"})
	if err != nil {
		t.Fatal(err)
	}
	// A host configuration pins the avatar: its provider id can no longer change (the Runtime reads it live).
	host, cfg := uuid.NewString(), uuid.NewString()
	e.exec(t, `INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	e.exec(t, `INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status, avatar_catalog_id) VALUES ($1, $2, $3, 1, 'active', $4)`, cfg, host, tenant, avatar.ID)
	newFace := "7ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5"
	if _, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{AvatarID: &newFace}); !errors.Is(err, domain.ErrBYOKAvatarInUse) {
		t.Fatalf("changing the id of an avatar in use: %v", err)
	}
	// ... but a rename and a move to another connection of the same provider are fine.
	rename := "Cô Lan 2"
	if got, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{DisplayName: &rename, ConnectionID: &c2.ID}); err != nil || got.DisplayName != rename || got.ConnectionID != c2.ID {
		t.Fatalf("rename/move: %+v %v", got, err)
	}
	// Deleting the connection hides the avatar (the picker stops offering it) but keeps the row.
	n, err := e.ownerRepo.DeleteAvatarConnection(ctx, tenant, "", c2.ID)
	if err != nil || n != 1 {
		t.Fatalf("delete: n=%d err=%v", n, err)
	}
	list, err := e.ownerRepo.ListByokAvatars(ctx, tenant)
	if err != nil || len(list) != 1 || list[0].Available || list[0].Status != "hidden" || list[0].UnavailableReason != "connection_deleted" {
		t.Fatalf("avatar after connection delete: %+v %v", list, err)
	}
	var visible int
	if err := e.admin.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog WHERE id = $1 AND status = 'active'`, avatar.ID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("hidden avatar must not be in the active catalog: %d %v", visible, err)
	}
	// Re-linking to a live connection of the same provider re-activates it.
	c3 := e.conn(t, e.ownerRepo, tenant, "simli")
	if got, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{ConnectionID: &c3.ID}); err != nil || got.Status != "active" || !got.Available {
		t.Fatalf("relink: %+v %v", got, err)
	}
	// Retire keeps the row (a host configuration still references it) and removes it from the list.
	if err := e.ownerRepo.RetireByokAvatar(ctx, tenant, "", avatar.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := e.ownerRepo.ListByokAvatars(ctx, tenant); len(list) != 0 {
		t.Fatalf("retired avatar still listed: %+v", list)
	}
	var stillThere int
	if err := e.admin.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog WHERE id = $1 AND status = 'retired'`, avatar.ID).Scan(&stillThere); err != nil || stillThere != 1 {
		t.Fatalf("retired row must remain: %d %v", stillThere, err)
	}
}

func TestBYOKPostgresPlatformCatalogUnaffected(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	a, b := e.tenant(t), e.tenant(t)
	connA := e.conn(t, e.ownerRepo, a, "simli")
	if _, err := e.ownerRepo.CreateByokAvatar(ctx, a, "", domain.NewByokAvatar{ConnectionID: connA.ID, AvatarID: "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5", DisplayName: "Riêng A", Gender: "female", Language: "vi", SampleLine: "x"}); err != nil {
		t.Fatal(err)
	}
	catalog := NewPostgresAIRuntimeControlRepository(e.admin)
	byTenant := func(tenant string) map[string]*domain.AvatarCatalog {
		rows, err := catalog.ListVisibleAvatarCatalog(ctx, tenant)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*domain.AvatarCatalog{}
		for _, r := range rows {
			out[r.Slug] = r
		}
		return out
	}
	for tenant, wantCustom := range map[string]bool{a: true, b: false} {
		rows := byTenant(tenant)
		for _, slug := range []string{"nhat-anh", "nu-mac-dinh"} {
			r := rows[slug]
			if r == nil || r.ConnectionID != "" || r.Provider != "lemonslice" || r.Kind != "lemonslice_agent" || r.OwnerTenantID != "" || !r.Eligible {
				t.Fatalf("platform avatar %s changed for %s: %+v", slug, tenant, r)
			}
		}
		custom := 0
		for _, r := range rows {
			if r.ConnectionID != "" {
				custom++
				if r.Provider != "simli" || r.OwnerTenantID != a || r.ConnectionID != connA.ID {
					t.Fatalf("custom avatar row: %+v", r)
				}
			}
		}
		if (custom == 1) != wantCustom || custom > 1 {
			t.Fatalf("tenant %s sees %d custom avatars (want custom=%v): a workspace's own avatar must be visible only to it", tenant, custom, wantCustom)
		}
	}
	// The platform guard triggers of 000082 still protect platform rows (the last active platform avatar cannot be hidden).
	if _, err := e.admin.Exec(ctx, `UPDATE avatar_catalog SET status = 'hidden' WHERE owner_tenant_id IS NULL`); pgState(err) != "AV003" {
		t.Fatalf("hiding every platform avatar must still be refused (AV003), got %v", err)
	}
}

func TestBYOKPostgresAuditTrailHasNoSecret(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	c := e.conn(t, e.appRepo, tenant, "simli")
	if _, err := e.appRepo.RecordAvatarConnectionCheck(ctx, tenant, "", c.ID, "valid", "ok"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.appRepo.GetAvatarConnection(ctx, tenant, c.ID); err != nil || got.Status != "valid" || got.LastCheckCode == nil || *got.LastCheckCode != "ok" || got.LastCheckedAt == nil {
		t.Fatalf("check result not stored: %+v %v", got, err)
	}
	// unknown leaves the status alone
	if _, err := e.appRepo.RecordAvatarConnectionCheck(ctx, tenant, "", c.ID, "", "unknown"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.appRepo.GetAvatarConnection(ctx, tenant, c.ID); got.Status != "valid" {
		t.Fatalf("empty status must keep the status: %s", got.Status)
	}
	if _, err := e.appRepo.DeleteAvatarConnection(ctx, tenant, "", c.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := e.admin.Query(ctx, `SELECT action, target_type, target_id, array_to_string(changed_fields, ',') FROM tenant_audit_events WHERE tenant_id = $1 ORDER BY created_at, id`, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action, targetType, targetID, fields string
		if err := rows.Scan(&action, &targetType, &targetID, &fields); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(action+targetType+targetID+fields, "TOPSECRET") || targetType != "avatar_connection" || targetID != c.ID {
			t.Fatalf("audit row: %s %s %s %s", action, targetType, targetID, fields)
		}
		actions = append(actions, action)
	}
	if strings.Join(actions, ",") != "avatar_connection.create,avatar_connection.check,avatar_connection.check,avatar_connection.delete" {
		t.Fatalf("audit actions: %v", actions)
	}
}

func TestBYOKPostgresRelinkDoesNotUnhideAnAdminHiddenAvatar(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	c1, c2 := e.conn(t, e.ownerRepo, tenant, "simli"), e.conn(t, e.ownerRepo, tenant, "simli")
	avatar, err := e.ownerRepo.CreateByokAvatar(ctx, tenant, "", domain.NewByokAvatar{ConnectionID: c1.ID, AvatarID: "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5", DisplayName: "A", Gender: "female", Language: "vi", SampleLine: "x"})
	if err != nil {
		t.Fatal(err)
	}
	// A platform administrator hides it while its connection is perfectly fine: re-linking must not undo that decision.
	e.exec(t, `UPDATE avatar_catalog SET status = 'hidden' WHERE id = $1`, avatar.ID)
	got, err := e.ownerRepo.UpdateByokAvatar(ctx, tenant, "", avatar.ID, domain.ByokAvatarPatch{ConnectionID: &c2.ID})
	if err != nil || got.Status != "hidden" {
		t.Fatalf("admin-hidden avatar was re-activated: %+v %v", got, err)
	}
}

func TestBYOKPostgresDeleteConnectionRacingAvatarCreate(t *testing.T) {
	e := byokSetup(t)
	ctx := context.Background()
	tenant := e.tenant(t)
	for i := 0; i < 15; i++ {
		c := &domain.AvatarConnection{ID: uuid.NewString(), Provider: "lemonslice", Label: "x", SecretHint: "1234"}
		if err := e.ownerRepo.CreateAvatarConnection(ctx, tenant, "", c, []byte("c"), "k1"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = e.ownerRepo.CreateByokAvatar(ctx, tenant, "", domain.NewByokAvatar{ConnectionID: c.ID, AvatarID: "agent_race" + uuid.NewString()[:8], DisplayName: "r", Gender: "male", Language: "vi", SampleLine: "x"})
		}()
		go func() {
			defer wg.Done()
			_, _ = e.ownerRepo.DeleteAvatarConnection(ctx, tenant, "", c.ID)
		}()
		wg.Wait()
		var bad int
		if err := e.admin.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog a JOIN tenant_avatar_connections c ON c.id = a.connection_id WHERE a.connection_id = $1 AND a.status = 'active' AND c.deleted_at IS NOT NULL`, c.ID).Scan(&bad); err != nil || bad != 0 {
			t.Fatalf("round %d: an active avatar points at a deleted connection (%d, %v)", i, bad, err)
		}
	}
}
