package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Real-Postgres suite for avatar administration. LIVENTO_AVATAR_TEST_DATABASE_URL is a SUPERUSER URL of a local, fully migrated,
// disposable database; LIVENTO_AVATAR_TEST_MIGRATION_DATABASE_URL (optional) is a second one with no avatar history for the
// down-migration proof. The suite creates its own restricted login role to exercise the production privilege model.

func avatarTestURL(t *testing.T, env string) string {
	t.Helper()
	raw := os.Getenv(env)
	if raw == "" {
		t.Skip("set " + env + " for the avatar administration Postgres suite")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	host, db := u.Hostname(), strings.TrimPrefix(u.Path, "/")
	if (host != "127.0.0.1" && host != "localhost" && host != "::1") || !strings.HasPrefix(db, "livento_") {
		t.Fatalf("refusing to run against %s/%s: only a local disposable livento_* database", host, db)
	}
	return raw
}

type avatarEnv struct {
	t      *testing.T
	admin  *pgxpool.Pool
	login  *pgxpool.Pool
	repo   *pgRepository
	group  string
	user   string
	loginU string
}

func newAvatarEnv(t *testing.T) *avatarEnv {
	t.Helper()
	raw := avatarTestURL(t, "LIVENTO_AVATAR_TEST_DATABASE_URL")
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	e := &avatarEnv{t: t, admin: admin}
	t.Cleanup(admin.Close)
	// Earlier suites replay migration 000082 (re-runnable by design), which resets the row policies to platform-only: re-apply
	// 000091 on top so every test sees the state the full migration chain ends in.
	e.exec(a2MigrationSQL(t, "000082_platform_admin_avatar_catalog.up.sql"))
	e.exec(a2MigrationSQL(t, "000091_admin_private_avatars.up.sql"))
	if err := admin.QueryRow(ctx, `SELECT 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&e.group); err != nil {
		t.Fatal(err)
	}
	e.user = "avatar_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	e.exec(`CREATE ROLE ` + e.user + ` LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD 'avatarpw'`)
	e.exec(`GRANT ` + e.group + ` TO ` + e.user)
	e.exec(`ALTER ROLE ` + e.user + ` SET default_transaction_isolation = 'read committed'`)
	u, _ := url.Parse(raw)
	u.User = url.UserPassword(e.user, "avatarpw")
	e.login, err = pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	e.repo = &pgRepository{avatars: e.login}
	t.Cleanup(func() {
		e.login.Close()
		_, _ = admin.Exec(ctx, `DROP OWNED BY `+e.user)
		_, _ = admin.Exec(ctx, `DROP ROLE `+e.user)
	})
	return e
}

func (e *avatarEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.admin.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *avatarEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func pgCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

func avatarCode(err error) string {
	var ae *avatarErr
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func str(s string) *string { return &s }

func newSlug() string { return "av-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }

func goodFields() avatarFields {
	return avatarFields{DisplayName: "Test", Gender: "female", Language: "vi", Kind: "lemonslice_agent", ProviderRef: "agent_0123456789abcdef", SampleLine: "Xin chào",
		ThumbnailURL: str("https://cdn.example.test/a.png"), Tier: "standard", SortOrder: 50}
}

func (e *avatarEnv) apply(w avatarWrite) (avatarWriteResult, error) {
	if w.Key == "" {
		w.Key = uuid.NewString()
	}
	if w.RequestHash == "" {
		w.RequestHash = strings.Repeat("a", 64)
	}
	if w.Operator == "" {
		w.Operator = operatorSubject
	}
	if w.Reason == "" {
		w.Reason = "kiểm thử"
	}
	return e.repo.ApplyAvatarWrite(context.Background(), w)
}

func (e *avatarEnv) create(f avatarFields) avatarView {
	e.t.Helper()
	res, err := e.apply(avatarWrite{Op: "create", Slug: newSlug(), Fields: f})
	if err != nil || res.Status != 201 {
		e.t.Fatalf("create: %v %d", err, res.Status)
	}
	return e.avatarOf(res)
}

func (e *avatarEnv) avatarOf(res avatarWriteResult) avatarView {
	e.t.Helper()
	var out struct {
		Avatar avatarView `json:"avatar"`
	}
	if err := json.Unmarshal(res.Result, &out); err != nil {
		e.t.Fatal(err)
	}
	return out.Avatar
}

func (e *avatarEnv) setStatus(a avatarView, status string) (avatarView, error) {
	res, err := e.apply(avatarWrite{Op: "status", ID: a.ID, Status: status, Expected: a.UpdatedAt})
	if err != nil {
		return a, err
	}
	return e.avatarOf(res), nil
}

func (e *avatarEnv) current(id string) avatarView {
	e.t.Helper()
	d, err := e.repo.GetAvatar(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return d.Avatar
}

func TestAvatarLifecycleIdempotencyAndConflicts(t *testing.T) {
	e := newAvatarEnv(t)
	e.exec(`INSERT INTO service_plans (code, name, amount_vnd, billing_period_months) VALUES ('avatar-test-plan', 'T', 0, 1) ON CONFLICT DO NOTHING`)
	f := goodFields()
	slug := newSlug()
	key := uuid.NewString()
	res, err := e.apply(avatarWrite{Op: "create", Slug: slug, Fields: f, Key: key, RequestHash: strings.Repeat("b", 64)})
	if err != nil || res.Status != 201 || res.Replayed {
		t.Fatalf("%v %+v", err, res)
	}
	a := e.avatarOf(res)
	if a.Status != "hidden" || a.Slug != slug {
		t.Fatalf("a new avatar is hidden: %+v", a)
	}
	// Replay: same key + same hash returns the original answer and writes nothing.
	again, err := e.apply(avatarWrite{Op: "create", Slug: slug, Fields: f, Key: key, RequestHash: strings.Repeat("b", 64)})
	if err != nil || !again.Replayed || again.Status != 201 || string(again.Result) != string(res.Result) && !jsonEqual(again.Result, res.Result) {
		t.Fatalf("replay: %v %+v", err, again)
	}
	if e.count(`SELECT count(*) FROM avatar_catalog_history WHERE idempotency_key = $1::uuid`, key) != 1 || e.count(`SELECT count(*) FROM avatar_catalog WHERE slug = $1`, slug) != 1 {
		t.Fatal("a replay writes nothing")
	}
	// Same key, other request or other operator: a conflict, nothing written.
	if _, err := e.apply(avatarWrite{Op: "create", Slug: newSlug(), Fields: f, Key: key, RequestHash: strings.Repeat("c", 64)}); avatarCode(err) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("other hash: %v", err)
	}
	if _, err := e.apply(avatarWrite{Op: "create", Slug: slug, Fields: f, Key: key, RequestHash: strings.Repeat("b", 64), Operator: secondSubject}); avatarCode(err) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("other operator: %v", err)
	}
	// Duplicate slug under a new key.
	if _, err := e.apply(avatarWrite{Op: "create", Slug: slug, Fields: f}); avatarCode(err) != "AVATAR_SLUG_TAKEN" {
		t.Fatalf("slug: %v", err)
	}
	// Unknown and known plan codes.
	bad := f
	bad.MinPlanCode = str("no-such-plan")
	if _, err := e.apply(avatarWrite{Op: "create", Slug: newSlug(), Fields: bad}); avatarCode(err) != "AVATAR_PLAN_UNKNOWN" {
		t.Fatalf("plan: %v", err)
	}
	f.MinPlanCode = str("avatar-test-plan")
	// Update: stale expected_updated_at, then a good one, then a replay of that good one (stale by now) returns the original.
	stale := a.UpdatedAt.Add(-time.Second)
	if _, err := e.apply(avatarWrite{Op: "update", ID: a.ID, Fields: f, Expected: stale}); avatarCode(err) != "AVATAR_CHANGED" {
		t.Fatalf("stale: %v", err)
	}
	f.DisplayName = "Đổi tên"
	ukey := uuid.NewString()
	up, err := e.apply(avatarWrite{Op: "update", ID: a.ID, Fields: f, Expected: a.UpdatedAt, Key: ukey})
	if err != nil || up.Status != 200 {
		t.Fatalf("update: %v", err)
	}
	b := e.avatarOf(up)
	if b.DisplayName != "Đổi tên" || b.MinPlanCode == nil || !b.UpdatedAt.After(a.UpdatedAt) {
		t.Fatalf("%+v", b)
	}
	if rep, err := e.apply(avatarWrite{Op: "update", ID: a.ID, Fields: f, Expected: a.UpdatedAt, Key: ukey}); err != nil || !rep.Replayed || rep.Status != 200 {
		t.Fatalf("a retry after success is the original answer, not AVATAR_CHANGED: %v %+v", err, rep)
	}
	if _, err := e.apply(avatarWrite{Op: "update", ID: a.ID, Fields: f, Expected: b.UpdatedAt, Slug: "other-slug"}); avatarCode(err) != "AVATAR_IMMUTABLE_FIELD" {
		t.Fatalf("slug change: %v", err)
	}
	// Status rules: unchanged, activation needs a thumbnail, stale.
	if _, err := e.setStatus(b, "hidden"); avatarCode(err) != "AVATAR_STATUS_UNCHANGED" {
		t.Fatalf("%v", err)
	}
	noThumb := goodFields()
	noThumb.ThumbnailURL = nil
	c := e.create(noThumb)
	if _, err := e.setStatus(c, "active"); avatarCode(err) != "AVATAR_INVALID" {
		t.Fatalf("activation needs a thumbnail: %v", err)
	}
	if _, err := e.apply(avatarWrite{Op: "status", ID: b.ID, Status: "active", Expected: stale}); avatarCode(err) != "AVATAR_CHANGED" {
		t.Fatalf("%v", err)
	}
	act, err := e.setStatus(b, "active")
	if err != nil || act.Status != "active" {
		t.Fatalf("%v %+v", err, act)
	}
	// An active avatar cannot lose its thumbnail through an edit.
	f.ThumbnailURL = nil
	if _, err := e.apply(avatarWrite{Op: "update", ID: a.ID, Fields: f, Expected: act.UpdatedAt}); avatarCode(err) != "AVATAR_INVALID" {
		t.Fatalf("%v", err)
	}
	if _, err := e.apply(avatarWrite{Op: "status", ID: uuid.NewString(), Status: "hidden", Expected: time.Now()}); avatarCode(err) != "AVATAR_NOT_FOUND" {
		t.Fatalf("%v", err)
	}
	// History: create + update + status, with before/after, newest first.
	d, err := e.repo.GetAvatar(context.Background(), a.ID)
	if err != nil || len(d.History) != 3 || d.History[0].Action != "status" || d.History[2].Action != "create" || d.History[2].Before != nil && string(d.History[2].Before) != "null" || len(d.History[0].Before) < 2 {
		t.Fatalf("%v %+v", err, d.History)
	}
	list, err := e.repo.ListAvatars(context.Background(), []string{"active", "hidden"})
	if err != nil || len(list) < 3 {
		t.Fatalf("%v %d", err, len(list))
	}
	// Through the real handler: the same key twice is one write.
	c2 := testConfig()
	c2.AvatarEnabled, c2.AvatarAssetHosts = true, []string{"cdn.example.test"}
	h := newHandler(c2, &avatarHandlerRepo{avatarRepository: e.repo}, time.Now)
	body := goodCreate()
	body["slug"] = newSlug()
	hkey := uuid.NewString()
	w1 := sendAvatar(h, "POST", avatarsPrefix, adminToken(t, c2), hkey, jsonOf(t, body))
	w2 := sendAvatar(h, "POST", avatarsPrefix, adminToken(t, c2), hkey, jsonOf(t, body))
	if w1.Code != 201 || w2.Code != 201 || w2.Header().Get("Idempotent-Replayed") != "true" || !jsonEqual(w1.Body.Bytes(), w2.Body.Bytes()) {
		t.Fatalf("%d %d %s %s", w1.Code, w2.Code, w1.Body, w2.Body)
	}
	body["reason"] = "lý do khác hẳn"
	if w := sendAvatar(h, "POST", avatarsPrefix, adminToken(t, c2), hkey, jsonOf(t, body)); w.Code != 409 {
		t.Fatalf("same key, other body: %d", w.Code)
	}
}

type avatarHandlerRepo struct {
	stubRepository
	avatarRepository
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && func() bool { ja, _ := json.Marshal(x); jb, _ := json.Marshal(y); return string(ja) == string(jb) }()
}

func TestAvatarRoleCannotDeleteTruncateOrTouchProtectedColumns(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	a := e.create(goodFields())
	tenant, user := uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, user)
	denied := func(name, sql string, args ...any) {
		t.Helper()
		if _, err := e.login.Exec(ctx, sql, args...); pgCode(err) != "42501" {
			t.Fatalf("%s must be permission denied, got %v", name, err)
		}
	}
	cols := `(slug, display_name, gender, language, kind, provider_ref, sample_line, tier, status`
	vals := `, 'x', 'male', 'vi', 'lemonslice_agent', 'agent_0123456789abcdef', 's', 'standard', 'hidden'`
	denied("id on insert", `INSERT INTO avatar_catalog `+cols+`, id) VALUES ('`+newSlug()+`'`+vals+`, $1)`, uuid.NewString())
	denied("slug update", `UPDATE avatar_catalog SET slug = 'zzz-other' WHERE id = $1`, a.ID)
	denied("owner update", `UPDATE avatar_catalog SET owner_tenant_id = $2 WHERE id = $1`, a.ID, tenant)
	denied("updated_at update", `UPDATE avatar_catalog SET updated_at = now() WHERE id = $1`, a.ID)
	denied("delete", `DELETE FROM avatar_catalog WHERE id = $1`, a.ID)
	denied("truncate", `TRUNCATE avatar_catalog`)
	denied("history update", `UPDATE avatar_catalog_history SET reason = 'zzzzz'`)
	denied("history delete", `DELETE FROM avatar_catalog_history`)
	denied("history truncate", `TRUNCATE avatar_catalog_history`)
	denied("other table", `SELECT 1 FROM users LIMIT 1`)
	denied("plans other column", `SELECT name FROM service_plans LIMIT 1`)
	denied("plans write", `UPDATE service_plans SET code = code`)
	if _, err := e.login.Exec(ctx, `SELECT code FROM service_plans LIMIT 1`); err != nil {
		t.Fatalf("service_plans.code is readable: %v", err)
	}
	// The history key is a foreign key: no row about an avatar that does not exist.
	_, err := e.login.Exec(ctx, `INSERT INTO avatar_catalog_history (avatar_id, operator, action, idempotency_key, request_hash, before, after, result_status, result, reason)
		VALUES ($1, 'o', 'create', $2, $3, NULL, '{}', 201, '{}', 'abcd')`, uuid.NewString(), uuid.NewString(), strings.Repeat("a", 64))
	if pgCode(err) != "23503" {
		t.Fatalf("history avatar_id FK: %v", err)
	}
	// Even the table owner / superuser is stopped by the triggers (they are the last gate against a mistake).
	for name, sql := range map[string]string{
		"delete":           `DELETE FROM avatar_catalog WHERE id = '` + a.ID + `'`,
		"truncate":         `TRUNCATE avatar_catalog CASCADE`,
		"history update":   `UPDATE avatar_catalog_history SET reason = 'zzzzz'`,
		"history delete":   `DELETE FROM avatar_catalog_history`,
		"history truncate": `TRUNCATE avatar_catalog_history`,
	} {
		if _, err := e.admin.Exec(ctx, sql); err == nil {
			t.Fatalf("%s must be refused by its trigger", name)
		}
	}
	if e.count(`SELECT count(*) FROM avatar_catalog WHERE id = $1::uuid`, a.ID) != 1 {
		t.Fatal("the avatar survived")
	}
	// Private avatars (migration 000091): the administrator role creates one for a workspace, sees and manages it, and it
	// still goes with its tenant (workspace erasure). Owner and slug stay immutable (denied above and by the trigger).
	res, err := e.apply(avatarWrite{Op: "create", Slug: newSlug(), Fields: goodFields(), Owner: &tenant})
	if err != nil || res.Status != 201 {
		t.Fatalf("a private avatar can be created: %v %d", err, res.Status)
	}
	private := e.avatarOf(res)
	if private.OwnerTenantID == nil || *private.OwnerTenantID != tenant || private.Status != "hidden" {
		t.Fatalf("a private avatar is born hidden and carries its owner: %+v", private)
	}
	if got := e.current(private.ID); got.OwnerTenantID == nil || *got.OwnerTenantID != tenant {
		t.Fatalf("the owner is readable: %+v", got)
	}
	all, err := e.repo.ListAvatars(ctx, []string{"active", "hidden", "retired"})
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, x := range all {
		listed = listed || x.ID == private.ID
	}
	if !listed {
		t.Fatal("a private avatar is listed for the administrator")
	}
	activated, err := e.setStatus(private, "active")
	if err != nil || activated.Status != "active" {
		t.Fatalf("a private avatar can be activated: %v", err)
	}
	if _, err := e.setStatus(activated, "hidden"); err != nil {
		t.Fatalf("a private avatar can be hidden: %v", err)
	}
	unknown := uuid.NewString()
	if _, err := e.apply(avatarWrite{Op: "create", Slug: newSlug(), Fields: goodFields(), Owner: &unknown}); avatarCode(err) != "AVATAR_OWNER_UNKNOWN" {
		t.Fatalf("an unknown workspace is refused with its own code: %v", err)
	}
	e.exec(`DELETE FROM tenants WHERE id = $1`, tenant)
	if e.count(`SELECT count(*) FROM avatar_catalog WHERE id = $1::uuid`, private.ID) != 0 {
		t.Fatal("tenant deletion cascades to its private avatar")
	}
}
func TestAvatarLastActiveTriggerGuardsDirectAndMultiRowStatusUpdates(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	// Isolate the final-state checks from seeded active avatars without exercising the trigger during setup/cleanup.
	setStatus := func(ids []string, status string) {
		tx, err := e.admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE avatar_catalog SET status = $2 WHERE id = ANY($1::uuid[])`, ids, status); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := e.admin.Query(ctx, `SELECT id::text FROM avatar_catalog WHERE owner_tenant_id IS NULL AND status = 'active'`)
	if err != nil {
		t.Fatal(err)
	}
	var parked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		parked = append(parked, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	setStatus(parked, "hidden")
	t.Cleanup(func() { setStatus(parked, "active") })

	a, b := e.create(goodFields()), e.create(goodFields())
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'active' WHERE id = $1::uuid`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'active' WHERE id = $1::uuid`, b.ID); err != nil {
		t.Fatal(err)
	}
	// Direct SQL is allowed while another platform avatar remains active.
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'retired' WHERE id = $1::uuid`, a.ID); err != nil {
		t.Fatalf("a normal single retire with another active avatar must work: %v", err)
	}
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'active' WHERE id = $1::uuid`, a.ID); err != nil {
		t.Fatal(err)
	}
	// A direct, single-row update that would retire the only active avatar is rejected at the database boundary.
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'hidden' WHERE id = $1::uuid`, b.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'retired' WHERE id = $1::uuid`, a.ID)
	if pgCode(err) != "AV003" {
		t.Fatalf("direct retirement of every active avatar must fail with AV003: %v", err)
	}
	if avatarCode(mapAvatarDBError(err)) != "AVATAR_LAST_ACTIVE" {
		t.Fatalf("AV003 must map to the API last-active answer: %v", mapAvatarDBError(err))
	}
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'active' WHERE id = $1::uuid`, b.ID); err != nil {
		t.Fatal(err)
	}
	// The statement-level transition-table trigger evaluates the final state of a multi-row update.
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'retired' WHERE id = ANY($1::uuid[])`, []string{a.ID, b.ID}); pgCode(err) != "AV003" {
		t.Fatalf("multi-row retirement of every active avatar must fail with AV003: %v", err)
	}
	if e.count(`SELECT count(*) FROM avatar_catalog WHERE owner_tenant_id IS NULL AND status = 'active' AND id = ANY($1::uuid[])`, []string{a.ID, b.ID}) != 2 {
		t.Fatal("the rejected multi-row update must leave both avatars active")
	}
}

func TestAvatarLastActiveTriggerRejectsRepeatableReadSnapshot(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	// Keep only the two test avatars active, without using the trigger while arranging the fixture.
	var parked []string
	rows, err := e.admin.Query(ctx, `SELECT id::text FROM avatar_catalog WHERE owner_tenant_id IS NULL AND status = 'active'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		parked = append(parked, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	setStatus := func(ids []string, status string) {
		tx, err := e.admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE avatar_catalog SET status = $2 WHERE id = ANY($1::uuid[])`, ids, status); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	setStatus(parked, "hidden")
	t.Cleanup(func() { setStatus(parked, "active") })

	a, b := e.create(goodFields()), e.create(goodFields())
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'active' WHERE id = $1::uuid`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'active' WHERE id = $1::uuid`, b.ID); err != nil {
		t.Fatal(err)
	}
	rr, err := e.login.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Rollback(ctx)
	var active int
	if err := rr.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog WHERE owner_tenant_id IS NULL AND status = 'active'`).Scan(&active); err != nil || active != 2 {
		t.Fatalf("repeatable-read snapshot: active=%d err=%v", active, err)
	}
	if _, err := e.admin.Exec(ctx, `UPDATE avatar_catalog SET status = 'hidden' WHERE id = $1::uuid`, b.ID); err != nil {
		t.Fatal(err)
	}
	_, err = rr.Exec(ctx, `UPDATE avatar_catalog SET status = 'retired' WHERE id = $1::uuid`, a.ID)
	if pgCode(err) != "AV004" {
		t.Fatalf("stale repeatable-read snapshot must be rejected with AV004: %v", err)
	}
	if avatarCode(mapAvatarDBError(err)) != "AVATAR_READ_COMMITTED_REQUIRED" {
		t.Fatalf("AV004 must map to the read-committed API error: %v", mapAvatarDBError(err))
	}
	if err := rr.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// READ COMMITTED remains governed by the normal final-state check, which sees b's committed hidden status.
	if _, err := e.login.Exec(ctx, `UPDATE avatar_catalog SET status = 'retired' WHERE id = $1::uuid`, a.ID); pgCode(err) != "AV003" {
		t.Fatalf("read committed must keep the last-active check: %v", err)
	}
}

// referencing rows: a real host config (real foreign key) and a cast member (foreign keys off, only its pointer matters).
func (e *avatarEnv) referenceFromHostConfig(avatarID string) (cleanup func(), commit func()) {
	e.t.Helper()
	ctx := context.Background()
	user, tenant, host := uuid.NewString(), uuid.NewString(), uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, user)
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'h')`, host, tenant)
	tx, err := e.admin.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ai_host_configs (ai_host_id, tenant_id, version, avatar_catalog_id) VALUES ($1, $2, 1, $3)`, host, tenant, avatarID); err != nil {
		e.t.Fatal(err)
	}
	return func() { _ = tx.Rollback(ctx); e.exec(`DELETE FROM tenants WHERE id = $1`, tenant) }, func() {
		if err := tx.Commit(ctx); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *avatarEnv) referenceFromCastMember(avatarID string) func() {
	e.t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	tx, err := e.admin.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO stream_session_cast_members (id, tenant_id, stream_session_id, ai_host_id, ai_host_config_id, role, position, avatar_catalog_id)
		VALUES ($1, gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 'primary', 1, $2)`, id, avatarID); err != nil {
		e.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
	return func() { e.exec(`DELETE FROM stream_session_cast_members WHERE id = $1`, id) }
}

func TestAvatarImmutabilityTriggerAndTempTableShadowing(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	update := func(db interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}, id, set string) error {
		_, err := db.Exec(ctx, `UPDATE avatar_catalog SET `+set+` WHERE id = $1::uuid`, id)
		return err
	}
	// Unreferenced: provider_ref and kind may change; slug and owner never.
	free := e.create(goodFields())
	if err := update(e.login, free.ID, `provider_ref = 'agent_aaaaaaaaaaaaaaaa'`); err != nil {
		t.Fatalf("an unreferenced avatar may change its provider reference: %v", err)
	}
	if err := update(e.login, free.ID, `kind = 'lemonslice_image', provider_ref = 'https://cdn.example.test/i.png'`); err != nil {
		t.Fatal(err)
	}
	if err := update(e.admin, free.ID, `slug = 'cannot-rename'`); pgCode(err) != "AV002" {
		t.Fatalf("the slug is immutable even without references: %v", err)
	}
	tenant := uuid.NewString()
	user := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, user, user+"@example.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, user)
	if err := update(e.admin, free.ID, `owner_tenant_id = '`+tenant+`'`); pgCode(err) != "AV002" {
		t.Fatalf("the owner is immutable even without references: %v", err)
	}
	if err := update(e.admin, free.ID, `id = gen_random_uuid()`); pgCode(err) != "AV002" {
		t.Fatalf("the id is immutable: %v", err)
	}
	e.exec(`DELETE FROM tenants WHERE id = $1`, tenant)

	for name, setup := range map[string]func(string) func(){
		"host config": func(id string) func() { cleanup, commit := e.referenceFromHostConfig(id); commit(); return cleanup },
		"cast member": e.referenceFromCastMember,
	} {
		a := e.create(goodFields())
		cleanup := setup(a.ID)
		for _, set := range []string{`provider_ref = 'agent_bbbbbbbbbbbbbbbb'`, `kind = 'lemonslice_image'`} {
			if err := update(e.login, a.ID, set); pgCode(err) != "AV001" {
				t.Fatalf("%s: %s must be refused: %v", name, set, err)
			}
		}
		if err := update(e.admin, a.ID, `slug = 'x-y'`); pgCode(err) != "AV002" {
			t.Fatalf("%s: slug: %v", name, err)
		}
		// Everything else stays editable, and through the API the refusal is a business answer.
		if err := update(e.login, a.ID, `display_name = 'Tên mới', sample_line = 'câu mới', status = 'active'`); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f := goodFields()
		f.ProviderRef = "agent_cccccccccccccccc"
		if _, err := e.apply(avatarWrite{Op: "update", ID: a.ID, Fields: f, Expected: e.current(a.ID).UpdatedAt}); avatarCode(err) != "AVATAR_REFERENCED_IMMUTABLE" {
			t.Fatalf("%s: %v", name, err)
		}
		// A same-named TEMP table cannot hide the real references from the SECURITY DEFINER guard.
		conn, err := e.login.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, ddl := range []string{`CREATE TEMP TABLE ai_host_configs (avatar_catalog_id uuid)`, `CREATE TEMP TABLE stream_session_cast_members (avatar_catalog_id uuid)`,
			`CREATE TEMP TABLE avatar_catalog (id uuid, provider_ref text, kind text)`} {
			if _, err := conn.Exec(ctx, ddl); err != nil {
				t.Fatalf("%s: %v", ddl, err)
			}
		}
		if _, err := conn.Exec(ctx, `UPDATE public.avatar_catalog SET provider_ref = 'agent_dddddddddddddddd' WHERE id = $1::uuid`, a.ID); pgCode(err) != "AV001" {
			t.Fatalf("%s: shadowing tables must not defeat the guard: %v", name, err)
		}
		if _, err := conn.Exec(ctx, `DISCARD TEMP`); err != nil {
			t.Fatal(err)
		}
		conn.Release()
		cleanup()
	}
	// The function itself is not callable and runs with a pinned search_path.
	var secdef bool
	var cfg []string
	var acl *string
	if err := e.admin.QueryRow(ctx, `SELECT prosecdef, proconfig, proacl::text FROM pg_proc WHERE proname = 'avatar_catalog_guard_update' AND pronamespace = 'public'::regnamespace`).Scan(&secdef, &cfg, &acl); err != nil {
		t.Fatal(err)
	}
	if !secdef || len(cfg) != 1 || cfg[0] != "search_path=pg_catalog, pg_temp" || acl == nil || strings.Contains(*acl, "{=") || strings.Contains(*acl, ",=") {
		t.Fatalf("secdef=%v config=%v acl=%v", secdef, cfg, acl)
	}
	var owner, force int
	if err := e.admin.QueryRow(ctx, `SELECT count(*) FILTER (WHERE c.relowner = p.proowner), count(*) FILTER (WHERE c.relforcerowsecurity)
		FROM pg_proc p, pg_class c WHERE p.proname = 'avatar_catalog_guard_update' AND c.oid IN ('public.ai_host_configs'::regclass, 'public.stream_session_cast_members'::regclass)`).Scan(&owner, &force); err != nil {
		t.Fatal(err)
	}
	if owner != 2 || force != 0 {
		t.Fatalf("the guard owner must own both tables without FORCE RLS: %d %d", owner, force)
	}
}

func TestAvatarGuardWaitsForAConcurrentReference(t *testing.T) {
	e := newAvatarEnv(t)
	a := e.create(goodFields())
	cleanup, commit := e.referenceFromHostConfig(a.ID) // uncommitted: it holds FOR KEY SHARE on the avatar row
	defer cleanup()
	done := make(chan error, 1)
	go func() {
		_, err := e.login.Exec(context.Background(), `UPDATE avatar_catalog SET provider_ref = 'agent_eeeeeeeeeeeeeeee' WHERE id = $1::uuid`, a.ID)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the change must wait for the concurrent reference, not race past it: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	commit()
	if err := <-done; pgCode(err) != "AV001" {
		t.Fatalf("after the reference commits the change is refused: %v", err)
	}
}

func TestOnlyOneOfTwoLastActiveAvatarsCanBeRetiredConcurrently(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	// Park every other active platform avatar (triggers off so nothing else changes), restore afterwards.
	var parked []string
	rows, err := e.admin.Query(ctx, `SELECT id::text FROM avatar_catalog WHERE status = 'active' AND owner_tenant_id IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		parked = append(parked, id)
	}
	rows.Close()
	setStatus := func(ids []string, status string) {
		tx, err := e.admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = tx.Exec(ctx, `SET LOCAL session_replication_role = replica`)
		if _, err := tx.Exec(ctx, `UPDATE avatar_catalog SET status = $2 WHERE id = ANY($1::uuid[])`, ids, status); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	setStatus(parked, "hidden")
	t.Cleanup(func() { setStatus(parked, "active") })

	a, b := e.create(goodFields()), e.create(goodFields())
	var err2 error
	if a, err2 = e.setStatus(a, "active"); err2 != nil {
		t.Fatal(err2)
	}
	if b, err2 = e.setStatus(b, "active"); err2 != nil {
		t.Fatal(err2)
	}
	for round := 0; round < 8; round++ {
		a, b = e.current(a.ID), e.current(b.ID)
		var wg sync.WaitGroup
		results := make([]error, 2)
		start := make(chan struct{})
		for i, av := range []avatarView{a, b} {
			wg.Add(1)
			go func(i int, av avatarView) {
				defer wg.Done()
				<-start
				_, results[i] = e.apply(avatarWrite{Op: "status", ID: av.ID, Status: "retired", Expected: av.UpdatedAt})
			}(i, av)
		}
		close(start)
		wg.Wait()
		ok, last := 0, 0
		for _, err := range results {
			if err == nil {
				ok++
			} else if avatarCode(err) == "AVATAR_LAST_ACTIVE" {
				last++
			} else {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if ok != 1 || last != 1 || e.count(`SELECT count(*) FROM avatar_catalog WHERE status = 'active' AND owner_tenant_id IS NULL`) != 1 {
			t.Fatalf("round %d: exactly one removal succeeds (ok=%d last=%d)", round, ok, last)
		}
		// Bring the retired one back so the next round starts with two active avatars again.
		for _, av := range []avatarView{a, b} {
			if cur := e.current(av.ID); cur.Status == "retired" {
				if _, err := e.setStatus(cur, "active"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// A hidden avatar may always be removed from the list; the last active one never.
	only := e.current(a.ID)
	if _, err := e.setStatus(e.current(b.ID), "hidden"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.setStatus(only, "hidden"); avatarCode(err) != "AVATAR_LAST_ACTIVE" {
		t.Fatalf("%v", err)
	}
}

func TestAvatarAuditRouteCheckIsTheLastMigrationPlusTwoAndRoundTrips(t *testing.T) {
	routes := func(name string) map[string]bool {
		out := map[string]bool{}
		sql := a2MigrationSQL(t, name)
		m := regexp.MustCompile(`CHECK \(route IN \(([^)]+)\)\)`).FindAllStringSubmatch(sql, -1)
		if len(m) == 0 {
			t.Fatalf("%s has no route CHECK", name)
		}
		for _, r := range regexp.MustCompile(`'([a-z-]+)'`).FindAllStringSubmatch(m[len(m)-1][1], -1) {
			out[r[1]] = true
		}
		return out
	}
	prev, up, down := routes("000081_session_cost_events.up.sql"), routes("000082_platform_admin_avatar_catalog.up.sql"), routes("000082_platform_admin_avatar_catalog.down.sql")
	want := map[string]bool{"avatars": true, "avatar-commands": true}
	for r := range prev {
		want[r] = true
	}
	if len(up) != len(want) || len(down) != len(prev) {
		t.Fatalf("up=%d want=%d down=%d prev=%d", len(up), len(want), len(down), len(prev))
	}
	for r := range want {
		if !up[r] {
			t.Fatalf("up lacks %s", r)
		}
	}
	for r := range prev {
		if !down[r] {
			t.Fatalf("down lacks %s", r)
		}
	}
	if down["avatars"] || down["avatar-commands"] {
		t.Fatal("down must restore exactly the 000081 list")
	}
	// The live constraint agrees. Earlier suites in the same package (the A2 historical round trip) replay migration 000081
	// and so rebuild this CHECK without the avatar routes; 000082 up is re-runnable by design, so re-apply it first.
	e := newAvatarEnv(t)
	e.exec(a2MigrationSQL(t, "000082_platform_admin_avatar_catalog.up.sql"))
	var def string
	if err := e.admin.QueryRow(context.Background(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'platform_admin_audit_route_check'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	for r := range want {
		if !strings.Contains(def, "'"+r+"'") {
			t.Fatalf("live CHECK lacks %s", r)
		}
	}
}

// 000091 is additive and reversible: down puts the administrator role back on platform rows only, up widens it again. Run
// inside a transaction that is never committed.
func TestPrivateAvatarMigrationRoundTripsInsideARolledBackTransaction(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	tx, err := e.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	probe := func() (insertOwner bool, selectQual string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT has_column_privilege($1, 'public.avatar_catalog', 'owner_tenant_id', 'INSERT'),
			(SELECT qual FROM pg_policies WHERE tablename = 'avatar_catalog' AND policyname = 'avatar_catalog_platform_admin_select')`, e.group).Scan(&insertOwner, &selectQual); err != nil {
			t.Fatal(err)
		}
		return insertOwner, selectQual
	}
	if owner, qual := probe(); !owner || qual != "true" {
		t.Fatalf("after up: owner insert=%v select policy=%q", owner, qual)
	}
	if _, err := tx.Exec(ctx, a2MigrationSQL(t, "000091_admin_private_avatars.down.sql")); err != nil {
		t.Fatal(err)
	}
	if owner, qual := probe(); owner || qual != "(owner_tenant_id IS NULL)" {
		t.Fatalf("after down: owner insert=%v select policy=%q", owner, qual)
	}
	if _, err := tx.Exec(ctx, a2MigrationSQL(t, "000091_admin_private_avatars.up.sql")); err != nil {
		t.Fatal(err)
	}
	if owner, qual := probe(); !owner || qual != "true" {
		t.Fatalf("after up again: owner insert=%v select policy=%q", owner, qual)
	}
}
func TestAvatarDownMigrationPreservesEvidenceAndReplays(t *testing.T) {
	raw := avatarTestURL(t, "LIVENTO_AVATAR_TEST_MIGRATION_DATABASE_URL")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// Rolling back 000082 really means rolling back 000091 first (it added a grant 000082 knows nothing about).
	down := a2MigrationSQL(t, "000091_admin_private_avatars.down.sql") + "\n" + a2MigrationSQL(t, "000082_platform_admin_avatar_catalog.down.sql")
	up := a2MigrationSQL(t, "000082_platform_admin_avatar_catalog.up.sql") + "\n" + a2MigrationSQL(t, "000091_admin_private_avatars.up.sql")
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) // nothing here is ever committed
	must := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%v", err)
		}
	}
	assertEvidencePreserved := func(name string) {
		t.Helper()
		var history *string
		var roles, avatarRoutes, historyRows, auditRows int
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.avatar_catalog_history')::text,
			(SELECT count(*) FROM pg_roles WHERE rolname = 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16) AND NOT rolcanlogin),
			(SELECT count(*) FROM pg_constraint WHERE conname = 'platform_admin_audit_route_check' AND pg_get_constraintdef(oid) LIKE '%avatar%'),
			(SELECT count(*) FROM avatar_catalog_history),
			(SELECT count(*) FROM platform_admin_audit WHERE route IN ('avatars', 'avatar-commands'))`).Scan(&history, &roles, &avatarRoutes, &historyRows, &auditRows); err != nil {
			t.Fatal(err)
		}
		if history == nil || roles != 1 || avatarRoutes != 1 || (name == "audit row" && auditRows != 1) || (name == "history row" && historyRows != 1) {
			t.Fatalf("%s: evidence must survive down: history=%v roles=%d avatar-routes=%d history-rows=%d audit-rows=%d", name, history, roles, avatarRoutes, historyRows, auditRows)
		}
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog_history`).Scan(&n); err != nil || n != 0 {
		t.Skipf("the migration database already holds avatar history (%d, %v): use a clean one", n, err)
	}
	// 1) An audit row is evidence: down succeeds, preserves it and up can restore the re-creatable guards.
	must(`SAVEPOINT audit`)
	must(`INSERT INTO platform_admin_audit (route, outcome) VALUES ('avatar-commands', 'allowed')`)
	must(down)
	assertEvidencePreserved("audit row")
	must(up)
	must(`ROLLBACK TO SAVEPOINT audit`)
	// 2) A history row follows the same safe partial rollback path.
	must(`SAVEPOINT hist`)
	must(`INSERT INTO avatar_catalog_history (avatar_id, operator, action, idempotency_key, request_hash, before, after, result_status, result, reason)
		SELECT id, 'o', 'create', gen_random_uuid(), repeat('a', 64), NULL, '{}', 201, '{}', 'abcd' FROM avatar_catalog LIMIT 1`)
	must(down)
	assertEvidencePreserved("history row")
	must(up)
	must(`ROLLBACK TO SAVEPOINT hist`)
	// 3) A provisioned login membership also cannot make down fail. The group remains, while the
	// re-creatable migration objects are removed and can be replayed.
	must(`SAVEPOINT member`)
	member := "avatar_down_member_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	var group string
	if err := tx.QueryRow(ctx, `SELECT 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&group); err != nil {
		t.Fatal(err)
	}
	must(`CREATE ROLE ` + member + ` NOLOGIN`)
	must(`GRANT ` + group + ` TO ` + member)
	must(down)
	var memberRoles, memberships int
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pg_roles WHERE rolname = 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)),
		(SELECT count(*) FROM pg_auth_members m JOIN pg_roles r ON r.oid=m.roleid
		 WHERE r.rolname = 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16))`).Scan(&memberRoles, &memberships); err != nil {
		t.Fatal(err)
	}
	if memberRoles != 1 || memberships != 1 {
		t.Fatalf("member-protected group role must survive down: roles=%d memberships=%d", memberRoles, memberships)
	}
	must(up)
	must(`ROLLBACK TO SAVEPOINT member`)
	// 4) Without evidence or members the down fully reverts; the up replays cleanly.
	must(down)
	var tbl *string
	var roles, avatarRoutes int
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.avatar_catalog_history')::text, (SELECT count(*) FROM pg_roles WHERE rolname = 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16) AND NOT rolcanlogin),
		(SELECT count(*) FROM pg_constraint WHERE conname = 'platform_admin_audit_route_check' AND pg_get_constraintdef(oid) LIKE '%avatar%')`).Scan(&tbl, &roles, &avatarRoutes); err != nil {
		t.Fatal(err)
	}
	if tbl != nil || roles != 0 || avatarRoutes != 0 {
		t.Fatalf("history=%v roles=%d avatar routes in CHECK=%d", tbl, roles, avatarRoutes)
	}
	must(up)
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'avatar_catalog_%' AND NOT tgisinternal`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("triggers after replay: %d %v", n, err)
	}
}

func TestAvatarRoleValidationRejectsExtraPrivileges(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	if err := validateAvatarRole(ctx, e.login); err != nil {
		t.Fatalf("the intended login is accepted: %v", err)
	}
	e.exec(`ALTER ROLE ` + e.user + ` SET default_transaction_isolation = 'repeatable read'`)
	if err := validateAvatarRole(ctx, e.login); err == nil {
		t.Fatal("a login whose default isolation is not read committed is rejected")
	}
	e.exec(`ALTER ROLE ` + e.user + ` SET default_transaction_isolation = 'read committed'`)
	if err := validateAvatarRole(ctx, e.login); err != nil {
		t.Fatalf("the required default isolation is accepted: %v", err)
	}
	other := "avatar_other_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	e.exec(`CREATE ROLE ` + other + ` NOLOGIN`)
	t.Cleanup(func() { _, _ = e.admin.Exec(ctx, `DROP OWNED BY `+other); _, _ = e.admin.Exec(ctx, `DROP ROLE `+other) })
	for _, tc := range []struct{ name, grant, revoke string }{
		{"delete", `GRANT DELETE ON avatar_catalog TO %s`, `REVOKE DELETE ON avatar_catalog FROM %s`},
		{"truncate", `GRANT TRUNCATE ON avatar_catalog TO %s`, `REVOKE TRUNCATE ON avatar_catalog FROM %s`},
		{"id column insert", `GRANT INSERT (id) ON avatar_catalog TO %s`, `REVOKE INSERT (id) ON avatar_catalog FROM %s`},
		{"owner column update", `GRANT UPDATE (owner_tenant_id) ON avatar_catalog TO %s`, `REVOKE UPDATE (owner_tenant_id) ON avatar_catalog FROM %s`},
		{"id column update", `GRANT UPDATE (id) ON avatar_catalog TO %s`, `REVOKE UPDATE (id) ON avatar_catalog FROM %s`},
		{"slug column update", `GRANT UPDATE (slug) ON avatar_catalog TO %s`, `REVOKE UPDATE (slug) ON avatar_catalog FROM %s`},
		{"table-wide update", `GRANT UPDATE ON avatar_catalog TO %s`, `REVOKE UPDATE ON avatar_catalog FROM %s`},
		{"history update", `GRANT UPDATE ON avatar_catalog_history TO %s`, `REVOKE UPDATE ON avatar_catalog_history FROM %s`},
		{"another table", `GRANT SELECT ON users TO %s`, `REVOKE SELECT ON users FROM %s`},
		{"plans name", `GRANT SELECT (name) ON service_plans TO %s`, `REVOKE SELECT (name) ON service_plans FROM %s`},
		{"plans write", `GRANT UPDATE (name) ON service_plans TO %s`, `REVOKE UPDATE (name) ON service_plans FROM %s`},
		{"schema create", `GRANT CREATE ON SCHEMA public TO %s`, `REVOKE CREATE ON SCHEMA public FROM %s`},
		{"other sequence", `GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO %s`, `REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM %s; GRANT USAGE ON SEQUENCE avatar_catalog_history_id_seq TO %s`},
		{"membership", `GRANT ` + other + ` TO %s`, `REVOKE ` + other + ` FROM %s`},
	} {
		e.exec(strings.ReplaceAll(tc.grant, "%s", e.user))
		if err := validateAvatarRole(ctx, e.login); err == nil {
			t.Fatalf("%s must be rejected", tc.name)
		}
		e.exec(strings.ReplaceAll(tc.revoke, "%s", e.user))
		if err := validateAvatarRole(ctx, e.login); err != nil {
			t.Fatalf("after revoking %s: %v", tc.name, err)
		}
	}
	// A role that is not in the group at all is rejected too.
	e.exec(`REVOKE ` + e.group + ` FROM ` + e.user)
	if err := validateAvatarRole(ctx, e.login); err == nil {
		t.Fatal("a login outside the group is rejected")
	}
}

// A DSN runtime parameter can make every pooled connection start at REPEATABLE READ. Avatar writes must still run
// READ COMMITTED (the AV003/AV004 last-active guard is only sound there), so a legitimate retirement keeps working.
func TestAvatarWritesStayReadCommittedEvenWhenTheSessionDefaultIsNot(t *testing.T) {
	e := newAvatarEnv(t)
	ctx := context.Background()
	cfg := e.login.Config().Copy()
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	rr, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()
	var iso string
	if err := rr.QueryRow(ctx, `SHOW transaction_isolation`).Scan(&iso); err != nil || iso != "repeatable read" {
		t.Fatalf("fixture must start at repeatable read, got %q (%v)", iso, err)
	}
	repo := &pgRepository{avatars: rr}

	a := e.create(goodFields())
	b := e.create(goodFields())
	a, err = e.setStatus(a, "active")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.setStatus(b, "active"); err != nil {
		t.Fatal(err)
	}
	res, err := repo.ApplyAvatarWrite(ctx, avatarWrite{
		Op: "status", ID: a.ID, Status: "retired", Expected: a.UpdatedAt,
		Key: uuid.NewString(), RequestHash: strings.Repeat("d", 64), Operator: operatorSubject, Reason: "kiểm thử",
	})
	if err != nil || res.Status != 200 {
		t.Fatalf("a legitimate retirement must not fail under a repeatable-read session default: %v", err)
	}
	if e.current(a.ID).Status != "retired" {
		t.Fatal("the avatar was not retired")
	}
}
