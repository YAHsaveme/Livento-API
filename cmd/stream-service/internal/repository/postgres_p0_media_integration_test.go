package repository

import (
	"context"
	"errors"
	"github.com/livento/livento/pkg/safeerr"
	"net/url"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// PostgreSQL integration test of the P0-FB-010 D5 repository. It needs a
// disposable loopback database with every migration applied:
//
//	LIVENTO_P010_TEST_DATABASE_URL=postgres://...@127.0.0.1:PORT/livento_p010_test
//
// The role must be a non-superuser, non-BYPASSRLS owner of the tables (see newP0Env), and the
// database must be fresh per run. Without the URL the test SKIPS, and a skip is not evidence.
type p0Env struct {
	t                                   *testing.T
	db                                  *pgxpool.Pool // the table-owner role: fixtures for tables that are not FORCEd
	app                                 *pgxpool.Pool // the pool the repository uses: the owner itself, or a non-owner role
	repo                                *PostgresP0MediaRepository
	mode                                string
	tenant, session, host, config, user string
}

const (
	roleOwner    = "owner"     // the deployed shape: the service connects as the table owner
	roleNonOwner = "non_owner" // a restricted service role (SET ROLE p010_app)
)

func p0TestURL(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("LIVENTO_P010_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_P010_TEST_DATABASE_URL for the P0-FB-010 PostgreSQL integration test")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_p010_test" {
		t.Fatal("requires a loopback livento_p010_test database")
	}
	return raw
}

// forEachRole runs body once as the table owner and once as a non-owner role. A superuser or
// BYPASSRLS role would pass every isolation assertion vacuously, so newP0Env refuses them.
func forEachRole(t *testing.T, body func(t *testing.T, e *p0Env)) {
	t.Helper()
	for _, mode := range []string{roleOwner, roleNonOwner} {
		t.Run(mode, func(t *testing.T) { body(t, newP0Env(t, mode)) })
	}
}

func newP0Env(t *testing.T, mode string) *p0Env {
	t.Helper()
	raw := p0TestURL(t)
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var super, bypass, owns, forced bool
	if err := db.QueryRow(t.Context(), `
		SELECT r.rolsuper, r.rolbypassrls, c.relowner = r.oid, c.relforcerowsecurity
		FROM pg_roles r, pg_class c WHERE r.rolname = current_user AND c.relname = 'p0_media_sessions'`).
		Scan(&super, &bypass, &owns, &forced); err != nil {
		t.Fatal(err)
	}
	if super || bypass || !owns || !forced {
		t.Fatalf("test role must be the non-superuser, non-BYPASSRLS owner of FORCEd tables: super=%v bypassrls=%v owner=%v forced=%v", super, bypass, owns, forced)
	}
	app := db
	if mode == roleNonOwner {
		if _, err := db.Exec(t.Context(), `DO $$ BEGIN
			IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'p010_app') THEN CREATE ROLE p010_app NOLOGIN; END IF; END $$;
			GRANT p010_app TO CURRENT_USER WITH SET TRUE`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(t.Context(), `
			GRANT SELECT, INSERT, UPDATE, DELETE ON p0_media_sessions, p0_media_health_intervals TO p010_app;
			GRANT SELECT, INSERT, UPDATE ON session_egress_ledger TO p010_app;
			GRANT SELECT ON p0_media_evidence_v1, stream_sessions, ai_runtime_sessions TO p010_app;
			GRANT EXECUTE ON FUNCTION p0_media_work_v1(integer), p0_egress_due_v1(integer) TO p010_app`); err != nil {
			t.Fatal(err)
		}
		cfg, err := pgxpool.ParseConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
			_, err := c.Exec(ctx, `SET ROLE p010_app`)
			return err
		}
		if app, err = pgxpool.NewWithConfig(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Close)
	}
	e := &p0Env{t: t, db: db, app: app, repo: NewPostgresP0MediaRepository(app), mode: mode,
		tenant: uuid.NewString(), session: uuid.NewString(), host: uuid.NewString(), config: uuid.NewString(), user: uuid.NewString()}
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, e.user, e.user+"@p010.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, e.user)
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'h')`, e.host, e.tenant)
	e.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, e.config, e.host, e.tenant)
	// 012 database fence: a Facebook session needs a verified Page connection of the same tenant.
	connection := uuid.NewString()
	e.exec(`INSERT INTO platform_connections (id, tenant_id, platform, external_account_id, account_name, status)
		VALUES ($1, $2, 'facebook', 'page', 'p010 Page', 'active')`, connection, e.tenant)
	e.exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id, status, scheduled_start_at)
		VALUES ($1, $2, $3, $4, 'p010', 'facebook', 'page', $5, 'preparing', now())`, e.session, e.tenant, e.host, e.config, connection)
	return e
}

func (e *p0Env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatalf("%q: %v", sql, err)
	}
}

// tenantExec runs a raw statement on a FORCEd table as the owner with e's tenant set, like the repository does.
func (e *p0Env) tenantExec(sql string, args ...any) error {
	e.t.Helper()
	tx, err := e.db.Begin(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(e.t.Context(), `SELECT set_config('app.current_tenant', $1, true)`, e.tenant); err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(e.t.Context(), sql, args...); err != nil {
		return err
	}
	return tx.Commit(e.t.Context())
}

func (e *p0Env) id(generation string) domain.MediaIdentity {
	return domain.MediaIdentity{TenantID: e.tenant, StreamSessionID: e.session, RuntimeSessionID: "rt-1", Generation: generation}
}

func TestP0MediaRepositoryLeaseIdentityAndSave(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		now := time.Now().UTC()
		id := e.id(uuid.NewString())

		row, ok, err := e.repo.ClaimMediaSession(ctx, id, now, time.Minute)
		if err != nil || !ok || row.State != domain.MediaStatePending || row.Cleanup.Status != domain.MediaCleanupPending {
			t.Fatalf("claim: %+v ok=%v err=%v", row, ok, err)
		}
		// Single-flight: a second worker cannot take an unexpired lease; one row.
		if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, now, time.Minute); ok {
			t.Fatal("second worker took the lease")
		}
		row.State, row.StateEnteredAt, row.DestinationID, row.EgressID = domain.MediaStateEgressStarting, now, uuid.NewString(), "EG_1"
		row.Cleanup.Refs["egress"] = "stopped"
		if err := e.repo.SaveMediaSession(ctx, row, false); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, now, time.Minute); ok {
			t.Fatal("checkpoint released the lease")
		}
		if err := e.repo.SaveMediaSession(ctx, row, true); err != nil {
			t.Fatal(err)
		}
		again, ok, err := e.repo.ClaimMediaSession(ctx, id, now, time.Minute)
		if err != nil || !ok || again.EgressID != "EG_1" || again.State != domain.MediaStateEgressStarting || again.Cleanup.Refs["egress"] != "stopped" {
			t.Fatalf("resume: %+v ok=%v err=%v", again, ok, err)
		}
		rows, _ := e.repo.ListMediaSessions(ctx, e.tenant, e.session)
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1 per identity", len(rows))
		}
		// An expired lease can be taken over.
		if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, now.Add(2*time.Minute), time.Minute); !ok {
			t.Fatal("expired lease not reclaimable")
		}
		// State check constraint.
		if err := e.tenantExec(`UPDATE p0_media_sessions SET state = 'bogus' WHERE tenant_id = $1`, e.tenant); err == nil {
			t.Fatal("invalid state accepted")
		}
	})
}

func TestP0MediaRepositoryEvidenceIsCreatedOnceAndProjected(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.id(uuid.NewString())
		row, _, _ := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
		dest := uuid.NewString()
		row.EgressID, row.DestinationID = "EG_1", dest
		_ = e.repo.SaveMediaSession(ctx, row, true)

		at := time.Now().UTC().Truncate(time.Microsecond)
		first, created, err := e.repo.RecordMediaEvidence(ctx, id, "me:"+e.tenant+":abc", "turn-1", "utt-1", at)
		if err != nil || !created || first.MediaEvidenceID != "me:"+e.tenant+":abc" {
			t.Fatalf("first: %+v created=%v err=%v", first, created, err)
		}
		replay, created, err := e.repo.RecordMediaEvidence(ctx, id, "me:different", "turn-2", "utt-2", at.Add(time.Hour))
		if err != nil || created || replay.MediaEvidenceID != "me:"+e.tenant+":abc" || replay.OpeningTurnID != "turn-1" {
			t.Fatalf("replay: %+v created=%v err=%v", replay, created, err)
		}
		// The database refuses to rewrite it, and Save never carries it.
		if err := e.tenantExec(`UPDATE p0_media_sessions SET media_evidence_id = 'me:x' WHERE tenant_id = $1`, e.tenant); err == nil {
			t.Fatal("evidence rewritten")
		}
		// A second identity cannot reuse the evidence id.
		other, _, _ := e.repo.ClaimMediaSession(ctx, e.id(uuid.NewString()), time.Now(), time.Minute)
		other.EgressID = "EG_2"
		_ = e.repo.SaveMediaSession(ctx, other, true)
		if _, _, err := e.repo.RecordMediaEvidence(ctx, other.MediaIdentity, "me:"+e.tenant+":abc", "t", "u", at); err == nil {
			t.Fatal("duplicate media_evidence_id accepted")
		}
		// A row cannot carry evidence without its correlation.
		if err := e.tenantExec(`UPDATE p0_media_sessions SET media_evidence_id = 'me:orphan' WHERE id = $1`, other.ID); err == nil {
			t.Fatal("evidence without correlation accepted")
		}

		ev, err := e.repo.GetMediaEvidence(ctx, e.tenant, "me:"+e.tenant+":abc")
		if err != nil || ev.DestinationID != dest || ev.EgressID != "EG_1" || !ev.FirstBroadcastAt.Equal(at) || ev.Identity.Generation != id.Generation {
			t.Fatalf("projection: %+v err=%v", ev, err)
		}
		if _, err := e.repo.GetMediaEvidence(ctx, uuid.NewString(), "me:"+e.tenant+":abc"); err == nil {
			t.Fatal("evidence readable across tenants")
		}
	})
}

func TestP0MediaRepositoryIntervalsAreCloseOnce(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.id(uuid.NewString())
		_, _, _ = e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
		start := time.Now().UTC().Truncate(time.Microsecond)

		for i := 0; i < 3; i++ { // repeated observations keep one open interval
			if err := e.repo.OpenMediaInterval(ctx, id, domain.MediaSourceMedia, "egress_not_active", start.Add(time.Duration(i)*time.Second), start.Add(time.Duration(i)*time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.repo.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, "ingest_unhealthy", start, start); err != nil {
			t.Fatal(err)
		}
		if got, _ := e.repo.ListMediaIntervals(ctx, id); len(got) != 2 {
			t.Fatalf("intervals = %+v", got)
		}
		if err := e.repo.CloseMediaInterval(ctx, id, domain.MediaSourceMedia, start.Add(10*time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := e.repo.CloseMediaInterval(ctx, id, domain.MediaSourceMedia, start.Add(20*time.Second)); err != nil { // no open interval: no-op
			t.Fatal(err)
		}
		got, _ := e.repo.ListMediaIntervals(ctx, id)
		closed := 0
		for _, i := range got {
			if i.Source == domain.MediaSourceMedia {
				if i.EndedAt == nil || !i.EndedAt.Equal(start.Add(10*time.Second)) {
					t.Fatalf("media interval = %+v", i)
				}
				closed++
			}
		}
		if closed != 1 {
			t.Fatalf("closed = %d", closed)
		}
		// Edits other than closing an open interval once are refused by the database.
		for _, sql := range []string{
			`UPDATE p0_media_health_intervals SET ended_at = ended_at + interval '1 second' WHERE source = 'media'`,
			`UPDATE p0_media_health_intervals SET reason = 'x' WHERE source = 'platform'`,
			`UPDATE p0_media_health_intervals SET started_at = started_at - interval '1 hour' WHERE source = 'platform'`,
		} {
			if err := e.tenantExec(sql); err == nil {
				t.Fatalf("interval edit accepted: %s", sql)
			}
		}
	})
}

func TestP0MediaRepositoryWorkAndClassification(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		if ok, err := e.repo.IsFacebookP0(ctx, e.tenant, e.session); err != nil || !ok {
			t.Fatalf("IsFacebookP0 = %v %v", ok, err)
		}
		e.exec(`UPDATE stream_sessions SET catalog_preparation_mode = 'legacy' WHERE id = $1`, e.session)
		if ok, _ := e.repo.IsFacebookP0(ctx, e.tenant, e.session); ok {
			t.Fatal("legacy session classified P0")
		}
		e.exec(`UPDATE stream_sessions SET catalog_preparation_mode = 'merchant_preparation_required' WHERE id = $1`, e.session)
		has := func() bool {
			items, err := e.repo.ListMediaWork(ctx, 200)
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range items {
				if i.SessionID == e.session {
					return true
				}
			}
			return false
		}
		if !has() {
			t.Fatal("preparing Facebook P0 session has no work")
		}
		id := e.id(uuid.NewString())
		row, _, _ := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
		e.exec(`UPDATE stream_sessions SET status = 'ended' WHERE id = $1`, e.session)
		if !has() {
			t.Fatal("ended session with an uncleaned media row has no cleanup work")
		}
		row.State, row.StateEnteredAt = domain.MediaStateCleaned, time.Now()
		_ = e.repo.SaveMediaSession(ctx, row, true)
		if has() {
			t.Fatal("cleaned session still has work")
		}
	})
}

// evidenceRow creates a claimed session with correlated first-broadcast evidence for e's tenant.
func (e *p0Env) evidenceRow(evidenceID string) domain.MediaIdentity {
	e.t.Helper()
	ctx := context.Background()
	id := e.id(uuid.NewString())
	row, _, err := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
	if err != nil {
		e.t.Fatal(err)
	}
	row.EgressID, row.DestinationID = "EG_1", uuid.NewString()
	if err := e.repo.SaveMediaSession(ctx, row, true); err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.repo.RecordMediaEvidence(ctx, id, evidenceID, "turn-1", "utt-1", time.Now().UTC()); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// scopedCounts counts a relation's rows in a transaction that sets only the given settings.
func (e *p0Env) scopedCounts(rel string, own string, settings map[string]string) (ownN, foreignN int) {
	e.t.Helper()
	tx, err := e.app.Begin(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for k, v := range settings {
		if _, err := tx.Exec(e.t.Context(), `SELECT set_config($1, $2, true)`, k, v); err != nil {
			e.t.Fatal(err)
		}
	}
	if err := tx.QueryRow(e.t.Context(), `SELECT count(*) FILTER (WHERE tenant_id = $1), count(*) FILTER (WHERE tenant_id <> $1) FROM `+rel, own).
		Scan(&ownN, &foreignN); err != nil {
		e.t.Fatal(err)
	}
	return ownN, foreignN
}

// F5: the D3 view and the D5 tables must apply the reader's tenant RLS to the ACTUAL role, and
// the deployed service role is the table owner, which bypasses plain RLS. Before the fix
// (ENABLE without FORCE) the owner-mode run saw tenant B's rows through both relations.
func TestP0MediaEvidenceViewAndTablesHonorTenantRLS(t *testing.T) {
	forEachRole(t, func(t *testing.T, a *p0Env) {
		b := newP0Env(t, a.mode)
		a.evidenceRow("me:" + a.tenant)
		b.evidenceRow("me:" + b.tenant)
		for _, rel := range []string{"p0_media_sessions", "p0_media_evidence_v1", "p0_media_health_intervals"} {
			if own, foreign := a.scopedCounts(rel, a.tenant, map[string]string{"app.current_tenant": a.tenant}); foreign != 0 || (rel != "p0_media_health_intervals" && own != 1) {
				t.Fatalf("%s as tenant A: own=%d foreign=%d, want 1 and 0", rel, own, foreign)
			}
			// No tenant setting fails closed: nothing is visible, not everything.
			if own, foreign := a.scopedCounts(rel, a.tenant, nil); own+foreign != 0 {
				t.Fatalf("%s without a tenant: own=%d foreign=%d, want none", rel, own, foreign)
			}
		}
		// The repository read path is tenant-scoped too.
		if _, err := a.repo.GetMediaEvidence(t.Context(), a.tenant, "me:"+b.tenant); err == nil {
			t.Fatal("tenant A read tenant B's evidence through the repository")
		}
	})
}

// The media join worker lists work across tenants through p0_media_work_v1 for both roles.
func TestP0MediaWorkScanListsAllTenantsThroughTheFunction(t *testing.T) {
	forEachRole(t, func(t *testing.T, a *p0Env) {
		b := newP0Env(t, a.mode)
		a.evidenceRow("me:" + a.tenant)
		b.evidenceRow("me:" + b.tenant)
		items, err := a.repo.ListMediaWork(t.Context(), 200)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, i := range items {
			seen[i.SessionID] = true
		}
		if !seen[a.session] || !seen[b.session] {
			t.Fatalf("ListMediaWork missed a tenant under %s role: a=%v b=%v", a.mode, seen[a.session], seen[b.session])
		}
	})
}

// Round-3 HIGH: the old cross-tenant policies were opened by the custom setting app.p0_media_scan,
// which any SQL-capable role can SET (Codex read 18 tenants' rows). Now a role that sets it (or
// any setting) sees nothing across tenants on either table, cannot assume the scanner role, and a
// role without EXECUTE cannot call the scan function.
func TestP0MediaScanSettingGrantsNothingToOrdinaryRoles(t *testing.T) {
	a := newP0Env(t, roleNonOwner)
	b := newP0Env(t, roleNonOwner)
	a.evidenceRow("me:" + a.tenant)
	b.evidenceRow("me:" + b.tenant)
	for _, rel := range []string{"p0_media_sessions", "p0_media_health_intervals", "stream_sessions"} {
		for _, settings := range []map[string]string{
			{"app.p0_media_scan": "on"},
			{"app.p0_media_scan": "on", "app.current_tenant": ""},
			{"app.p0_media_scan": "true", "app.current_tenant": a.tenant},
		} {
			own, foreign := a.scopedCounts(rel, a.tenant, settings)
			if foreign != 0 {
				t.Fatalf("%s with %v: %d foreign rows visible", rel, settings, foreign)
			}
			if _, has := settings["app.current_tenant"]; has && settings["app.current_tenant"] == "" && own != 0 {
				t.Fatalf("%s with an empty tenant: own=%d", rel, own)
			}
		}
	}
	// The setting alone grants no write either.
	tx, err := a.app.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT set_config('app.p0_media_scan', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if tag, err := tx.Exec(t.Context(), `UPDATE p0_media_sessions SET last_error_class = 'scan-write'`); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("scan setting allowed a write: rows=%d err=%v", tag.RowsAffected(), err)
	}
	// Nobody can assume the scanner role, the owner-shaped role included.
	var scanner string
	if err := a.db.QueryRow(t.Context(), `SELECT proowner::regrole::text FROM pg_proc WHERE proname = 'p0_media_work_v1'`).Scan(&scanner); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*p0Env{a, newP0Env(t, roleOwner)} {
		if _, err := e.db.Exec(t.Context(), `SET ROLE `+scanner); err == nil {
			t.Fatalf("SET ROLE %s succeeded", scanner)
		}
	}
	// The app role cannot re-grant itself the scanner either.
	if _, err := a.app.Exec(t.Context(), `GRANT `+scanner+` TO p010_app WITH SET TRUE`); err == nil {
		t.Fatal("app role granted itself the scanner role")
	}
	// EXECUTE is not public.
	a.exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'p010_noexec') THEN CREATE ROLE p010_noexec NOLOGIN; END IF; END $$;
		GRANT p010_noexec TO CURRENT_USER WITH SET TRUE`)
	conn, err := a.db.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), `SET ROLE p010_noexec`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(t.Context(), `SELECT * FROM p0_media_work_v1(10)`); err == nil {
		t.Fatal("role without EXECUTE ran the scan function")
	}
	_, _ = conn.Exec(t.Context(), `RESET ROLE`)
}

// F3: the last positive observation is stored per source, never moves backwards, and is
// exposed through the D3 read so a consumer can treat a stale value as unknown.
func TestP0MediaLastObservedOKIsMonotonicAndProjected(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.evidenceRow("me:" + e.tenant)
		t0 := time.Now().UTC().Truncate(time.Microsecond)
		for _, step := range []struct {
			source string
			at     time.Time
		}{{domain.MediaSourceMedia, t0}, {domain.MediaSourceMedia, t0.Add(-time.Minute)}, {domain.MediaSourcePlatform, t0.Add(5 * time.Second)}} {
			if err := e.repo.MarkMediaObservedOK(ctx, id, step.source, step.at); err != nil {
				t.Fatal(err)
			}
		}
		ev, err := e.repo.GetMediaEvidence(ctx, e.tenant, "me:"+e.tenant)
		if err != nil {
			t.Fatal(err)
		}
		if ev.MediaLastOKAt == nil || !ev.MediaLastOKAt.Equal(t0) || ev.PlatformLastOKAt == nil || !ev.PlatformLastOKAt.Equal(t0.Add(5*time.Second)) {
			t.Fatalf("last ok media=%v platform=%v", ev.MediaLastOKAt, ev.PlatformLastOKAt)
		}
		if err := e.repo.MarkMediaObservedOK(ctx, id, "bogus", t0); err == nil {
			t.Fatal("unknown source accepted")
		}
	})
}

// Round 4 R2: the D3 view is security_invoker, so a usage role needs SELECT on the view AND on
// the listed base-table columns (the runbook's grant set). This is that exact set, on a role that
// has nothing else; the base table's cleanup column stays unreadable.
func TestP0MediaEvidenceViewReadableWithDocumentedUsageGrants(t *testing.T) {
	e := newP0Env(t, roleOwner)
	e.evidenceRow("me:" + e.tenant)
	e.exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'p010_usage') THEN CREATE ROLE p010_usage NOLOGIN; END IF; END $$;
		GRANT p010_usage TO CURRENT_USER WITH SET TRUE`)
	read := func() (int, error) {
		tx, err := e.db.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(t.Context(), `SET LOCAL ROLE p010_usage`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `SELECT set_config('app.current_tenant', $1, true)`, e.tenant); err != nil {
			t.Fatal(err)
		}
		var n int
		err = tx.QueryRow(t.Context(), `SELECT count(*) FROM p0_media_evidence_v1`).Scan(&n)
		return n, err
	}
	e.exec(`REVOKE ALL ON p0_media_evidence_v1, p0_media_sessions FROM p010_usage`) // rerunnable on a reused database
	e.exec(`GRANT SELECT ON p0_media_evidence_v1 TO p010_usage`)
	if _, err := read(); err == nil {
		t.Fatal("view alone was enough; the runbook's base-table column grant would be unnecessary")
	}
	e.exec(`GRANT SELECT (media_evidence_id, tenant_id, stream_session_id, runtime_session_id, generation,
		first_broadcast_at, destination_id, egress_id, media_last_ok_at, platform_last_ok_at) ON p0_media_sessions TO p010_usage`)
	if n, err := read(); err != nil || n != 1 {
		t.Fatalf("documented grant set: count=%d err=%v, want 1", n, err)
	}
	tx, err := e.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, _ = tx.Exec(t.Context(), `SET LOCAL ROLE p010_usage`)
	if _, err := tx.Exec(t.Context(), `SELECT cleanup FROM p0_media_sessions`); err == nil {
		t.Fatal("usage role can read the cleanup column")
	}
}

// Round 4 O2: a batch smaller than the backlog must rotate. The worker claims what it gets (which
// bumps updated_at), and least-recently-touched sessions come first, so nothing starves.
func TestP0MediaWorkRotatesWhenBacklogExceedsBatch(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		for range 4 {
			newP0Env(t, e.mode)
		}
		ctx := context.Background()
		all, err := e.repo.ListMediaWork(ctx, 200)
		if err != nil || len(all) < 5 {
			t.Fatalf("backlog = %d err=%v", len(all), err)
		}
		const batch = 2
		seen := map[string]bool{}
		for round := 0; round <= (len(all)+batch-1)/batch && len(seen) < len(all); round++ {
			items, err := e.repo.ListMediaWork(ctx, batch)
			if err != nil || len(items) != batch {
				t.Fatalf("round %d: %d items err=%v", round, len(items), err)
			}
			for _, item := range items {
				seen[item.SessionID] = true
				id := domain.MediaIdentity{TenantID: item.TenantID, StreamSessionID: item.SessionID, RuntimeSessionID: "rt", Generation: uuid.NewString()}
				if _, _, err := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute); err != nil {
					t.Fatal(err)
				}
			}
		}
		if len(seen) < len(all) {
			t.Fatalf("starvation: saw %d of %d sessions", len(seen), len(all))
		}
	})
}

// F3: two workers. A claims, its lease expires, B claims and works, then A resumes and saves. A's
// save (checkpoint or release) must be rejected as stale, change nothing, and leave B's lease in place.
func TestP0MediaStaleClaimCannotOverwriteOrReleaseTheNewerClaim(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		now := time.Now().UTC()
		id := e.id(uuid.NewString())

		a, ok, err := e.repo.ClaimMediaSession(ctx, id, now, 45*time.Second)
		if err != nil || !ok || a.ClaimToken == "" {
			t.Fatalf("A claim: %+v ok=%v err=%v", a, ok, err)
		}
		later := now.Add(time.Minute) // A's lease expired
		b, ok, err := e.repo.ClaimMediaSession(ctx, id, later, 45*time.Second)
		if err != nil || !ok || b.ClaimToken == "" || b.ClaimToken == a.ClaimToken {
			t.Fatalf("B claim: %+v ok=%v err=%v", b, ok, err)
		}
		b.State, b.StateEnteredAt, b.EgressID = domain.MediaStateCleaning, later, "EG_B"
		b.Cleanup.Refs["egress"] = "stopped"
		b.Cleanup.Refs["platform_live"] = "ended"
		if err := e.repo.SaveMediaSession(ctx, b, false); err != nil {
			t.Fatal(err)
		}

		// A resumes (slow worker) and tries a checkpoint, then a release.
		a.State, a.StateEnteredAt, a.EgressID = domain.MediaStateIngestCheck, later, "EG_A"
		a.Cleanup.Refs["egress"] = "error"
		for _, release := range []bool{false, true} {
			if err := e.repo.SaveMediaSession(ctx, a, release); !errors.Is(err, domain.ErrMediaClaimStale) {
				t.Fatalf("stale save (release=%v) = %v, want ErrMediaClaimStale", release, err)
			}
		}
		rows, err := e.repo.ListMediaSessions(ctx, e.tenant, e.session)
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows: %v %v", rows, err)
		}
		got := rows[0]
		if got.State != domain.MediaStateCleaning || got.EgressID != "EG_B" || got.Cleanup.Refs["egress"] != "stopped" || got.Cleanup.Refs["platform_live"] != "ended" {
			t.Fatalf("the stale save overwrote B: %+v", got)
		}
		if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, later.Add(time.Second), time.Second); ok {
			t.Fatal("A's stale release cleared B's lease")
		}
		// B still owns the row and finishes; a save after the release is stale too.
		b.State = domain.MediaStateCleaned
		if err := e.repo.SaveMediaSession(ctx, b, true); err != nil {
			t.Fatal(err)
		}
		if err := e.repo.SaveMediaSession(ctx, b, false); !errors.Is(err, domain.ErrMediaClaimStale) {
			t.Fatalf("save after release = %v, want ErrMediaClaimStale", err)
		}
		// Rows that were only read carry no token and cannot be saved at all.
		if err := e.repo.SaveMediaSession(ctx, rows[0], true); !errors.Is(err, domain.ErrMediaClaimStale) {
			t.Fatalf("save of a listed row = %v", err)
		}
	})
}

// G2: the blocker class column only ever holds a machine code, whatever the worker passes.
func TestP0MediaLastErrorClassIsAlwaysAMachineCode(t *testing.T) {
	forEachRole(t, func(t *testing.T, e *p0Env) {
		ctx := context.Background()
		id := e.id(uuid.NewString())
		row, ok, err := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
		if err != nil || !ok {
			t.Fatal(err)
		}
		shape := regexp.MustCompile(`^[A-Za-z0-9_:.\-]{0,80}$|^invalid$`)
		for _, hostile := range safeerr.HostileStrings() {
			row.LastErrorClass, row.Cleanup.LastErrorClass = hostile, hostile
			if err := e.repo.SaveMediaSession(ctx, row, false); err != nil {
				t.Fatalf("%q: %v", hostile, err)
			}
			rows, _ := e.repo.ListMediaSessions(ctx, e.tenant, e.session)
			if len(rows) != 1 || !shape.MatchString(rows[0].LastErrorClass) || !shape.MatchString(rows[0].Cleanup.LastErrorClass) {
				t.Fatalf("hostile %q stored as %q / %q", hostile, rows[0].LastErrorClass, rows[0].Cleanup.LastErrorClass)
			}
		}
	})
}
