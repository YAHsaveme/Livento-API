package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Two service instances with independent connection pools share one session
// table: a session registered on A is honoured on B, and logout on B is
// enforced on A from the next request. Nothing is held in process memory.
func TestPlatformAdminSessionsPostgres(t *testing.T) {
	repoA, admin := testPGRepo(t)
	repoB := &pgRepository{read: testPool(t, "LIVENTO_028_TEST_READ_DATABASE_URL"), audit: testPool(t, "LIVENTO_028_TEST_AUDIT_DATABASE_URL")}
	if err := repoB.validateRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := testConfig()
	a := newHandler(c, repoA, time.Now, withSessions(repoA))
	b := newHandler(c, repoB, time.Now, withSessions(repoB))

	t.Run("cross-instance revocation", func(t *testing.T) {
		token, s, err := startSession(ctx, repoA, c, operatorSubject, 5*time.Minute, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if w := request(b, "GET", adminPrefix+"me", token); w.Code != 200 {
			t.Fatalf("session registered on A must be valid on B: %d %s", w.Code, w.Body.String())
		}
		if w := request(b, "POST", adminPrefix+"logout", token); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("logout on B: %d %s", w.Code, w.Body.String())
		}
		var revoked *time.Time
		if err := admin.QueryRow(ctx, `SELECT revoked_at FROM platform_admin_sessions WHERE jti=$1`, s.JTI).Scan(&revoked); err != nil || revoked == nil {
			t.Fatalf("revocation must be durable in PostgreSQL: %v %v", revoked, err)
		}
		if w := request(a, "GET", adminPrefix+"me", token); w.Code != http.StatusUnauthorized {
			t.Fatalf("revoked on B must be rejected on A: %d %s", w.Code, w.Body.String())
		}
		// A fresh instance (restart) still sees the revocation.
		c2 := newHandler(c, repoA, time.Now, withSessions(&pgRepository{audit: repoB.audit}))
		if w := request(c2, "GET", adminPrefix+"dashboard"+fixtureQuery, token); w.Code != http.StatusUnauthorized {
			t.Fatalf("revocation must survive instance restart: %d", w.Code)
		}
		first := *revoked
		if w := request(a, "POST", adminPrefix+"logout", token); w.Code != http.StatusNoContent {
			t.Fatalf("repeated logout is idempotent: %d", w.Code)
		}
		if err := admin.QueryRow(ctx, `SELECT revoked_at FROM platform_admin_sessions WHERE jti=$1`, s.JTI).Scan(&revoked); err != nil || !revoked.Equal(first) {
			t.Fatalf("repeated logout must keep the first revocation time: %v %v", revoked, err)
		}
		var routes []string
		rows, err := admin.Query(ctx, `SELECT route||':'||outcome FROM platform_admin_audit WHERE subject_id=$1 AND route IN ('me','logout') AND recorded_at > now()-interval '1 minute' ORDER BY recorded_at`, operatorSubject)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				t.Fatal(err)
			}
			routes = append(routes, r)
		}
		rows.Close()
		if len(routes) < 4 {
			t.Fatalf("me/logout must be durably audited: %v", routes)
		}
	})

	t.Run("unknown and expired sessions are inactive", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		if _, ok, err := repoA.ActiveSession(ctx, uuid.NewString(), operatorSubject, now); ok || err != nil {
			t.Fatalf("unknown jti: %v %v", ok, err)
		}
		s := adminSession{JTI: uuid.NewString(), Subject: operatorSubject, IssuedAt: now.Add(-10 * time.Minute), ExpiresAt: now.Add(-5 * time.Minute)}
		if err := repoA.RegisterSession(ctx, s, now); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := repoB.ActiveSession(ctx, s.JTI, operatorSubject, now); ok || err != nil {
			t.Fatalf("expired session: %v %v", ok, err)
		}
		live := adminSession{JTI: uuid.NewString(), Subject: operatorSubject, IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute)}
		if err := repoA.RegisterSession(ctx, live, now); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := repoB.ActiveSession(ctx, live.JTI, "00000000-0000-4000-8000-0000000000ff", now); ok {
			t.Fatal("a session is bound to its subject")
		}
		got, ok, err := repoB.ActiveSession(ctx, live.JTI, operatorSubject, now)
		if err != nil || !ok || !got.IssuedAt.Equal(live.IssuedAt) || !got.ExpiresAt.Equal(live.ExpiresAt) || got.IssuedAt.Location() != time.UTC {
			t.Fatalf("active session round trip: %+v %v %v", got, ok, err)
		}
		if err := repoA.RegisterSession(ctx, live, now); err == nil {
			t.Fatal("a jti is registered at most once")
		}
		long := adminSession{JTI: uuid.NewString(), Subject: operatorSubject, IssuedAt: now, ExpiresAt: now.Add(16 * time.Minute)}
		if err := repoA.RegisterSession(ctx, long, now); err == nil {
			t.Fatal("the schema caps a session at 15 minutes")
		}
	})

	t.Run("expired rows are removed in bounded batches", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		// Isolate from other rows: only count rows of this fixture subject.
		subject := "00000000-0000-4000-8000-0000000000ee"
		t.Cleanup(func() { _, _ = admin.Exec(ctx, `DELETE FROM platform_admin_sessions WHERE subject_id=$1`, subject) })
		execSQL(t, admin, `DELETE FROM platform_admin_sessions WHERE expires_at < $1`, now.Add(-5*time.Minute))
		execSQL(t, admin, `INSERT INTO platform_admin_sessions (jti,subject_id,issued_at,expires_at)
SELECT gen_random_uuid(), $1, $2::timestamptz - interval '10 minutes', $2::timestamptz - interval '6 minutes' FROM generate_series(1,150)`, subject, now.Add(-time.Hour))
		count := func() int {
			var n int
			if err := admin.QueryRow(ctx, `SELECT count(*) FROM platform_admin_sessions WHERE subject_id=$1`, subject).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		register := func() {
			s := adminSession{JTI: uuid.NewString(), Subject: operatorSubject, IssuedAt: now, ExpiresAt: now.Add(5 * time.Minute)}
			if err := repoA.RegisterSession(ctx, s, now); err != nil {
				t.Fatal(err)
			}
		}
		register()
		if n := count(); n != 150-sessionCleanupBatch {
			t.Fatalf("one registration deletes at most %d expired rows, left %d", sessionCleanupBatch, n)
		}
		register()
		if n := count(); n != 0 {
			t.Fatalf("expired rows must drain: %d", n)
		}
		// Recently expired rows (inside the 5-minute grace) are kept.
		execSQL(t, admin, `INSERT INTO platform_admin_sessions (jti,subject_id,issued_at,expires_at) VALUES (gen_random_uuid(),$1,$2::timestamptz - interval '6 minutes',$2::timestamptz - interval '1 minute')`, subject, now)
		register()
		if n := count(); n != 1 {
			t.Fatalf("grace window: %d", n)
		}
	})

	t.Run("least-privilege grants", func(t *testing.T) {
		var pgErr *pgconn.PgError
		for _, stmt := range []string{
			`UPDATE platform_admin_sessions SET expires_at = expires_at + interval '1 minute'`,
			`UPDATE platform_admin_sessions SET subject_id = subject_id`,
			`TRUNCATE platform_admin_sessions`,
			`UPDATE platform_admin_audit SET outcome = outcome`,
			`DELETE FROM platform_admin_audit`,
		} {
			if _, err := repoA.audit.Exec(ctx, stmt); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				t.Fatalf("audit role must be denied %q: %v", stmt, err)
			}
		}
		if _, err := repoA.read.Exec(ctx, `SELECT 1 FROM platform_admin_sessions LIMIT 1`); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("read role must not see sessions: %v", err)
		}
		// Startup validation rejects a widened session grant.
		var auditRole string
		if err := admin.QueryRow(ctx, `SELECT 'platform_admin_audit_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&auditRole); err != nil {
			t.Fatal(err)
		}
		execSQL(t, admin, `GRANT UPDATE (expires_at) ON platform_admin_sessions TO `+pgIdent(auditRole))
		t.Cleanup(func() {
			_, _ = admin.Exec(ctx, `REVOKE UPDATE (expires_at) ON platform_admin_sessions FROM `+pgIdent(auditRole))
		})
		if err := repoA.validateRoles(ctx); err == nil {
			t.Fatal("UPDATE on a session column other than revoked_at must fail startup validation")
		}
		execSQL(t, admin, `REVOKE UPDATE (expires_at) ON platform_admin_sessions FROM `+pgIdent(auditRole))
		execSQL(t, admin, `REVOKE DELETE ON platform_admin_sessions FROM `+pgIdent(auditRole))
		t.Cleanup(func() { _, _ = admin.Exec(ctx, `GRANT DELETE ON platform_admin_sessions TO `+pgIdent(auditRole)) })
		if err := repoA.validateRoles(ctx); err == nil {
			t.Fatal("a missing session grant must fail startup validation")
		}
		execSQL(t, admin, `GRANT DELETE ON platform_admin_sessions TO `+pgIdent(auditRole))
		if err := repoA.validateRoles(ctx); err != nil {
			t.Fatalf("restored grants: %v", err)
		}
	})

	t.Run("store unavailable fails closed", func(t *testing.T) {
		token, _, err := startSession(ctx, repoA, c, operatorSubject, 5*time.Minute, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		down := testPool(t, "LIVENTO_028_TEST_AUDIT_DATABASE_URL")
		down.Close()
		h := newHandler(c, repoA, time.Now, withSessions(&pgRepository{audit: down}))
		for _, path := range []string{"me", "dashboard" + fixtureQuery} {
			if w := request(h, "GET", adminPrefix+path, token); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s with the session store down: %d", path, w.Code)
			}
		}
		if w := request(h, "POST", adminPrefix+"logout", token); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("logout that cannot be recorded must not report success: %d", w.Code)
		}
	})
}

func pgIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

// The 000069 round trip on the isolated migration database: down is refused
// while me/logout/fx audit evidence exists, otherwise it restores the 000067
// route allowlist and removes the session table; up restores both.
func TestPlatformAdminSessionsMigrationPostgres(t *testing.T) {
	testPGRepo(t)
	pool := testA4MigrationPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	up, down := a2MigrationSQL(t, "000069_platform_admin_sessions.up.sql"), a2MigrationSQL(t, "000069_platform_admin_sessions.down.sql")
	exists := func() bool {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.platform_admin_sessions') IS NOT NULL`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if _, err := tx.Exec(ctx, up); err != nil || !exists() {
		t.Fatalf("up is idempotent on a migrated database: %v", err)
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT evidence"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_audit(route,outcome) VALUES ('logout','allowed')`); err != nil {
		t.Fatalf("logout must be an audited route: %v", err)
	}
	var pgErr *pgconn.PgError
	if _, err := tx.Exec(ctx, down); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("down must refuse to drop me/logout/fx audit evidence: %v", err)
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT evidence"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, down); err != nil || exists() {
		t.Fatalf("down: %v", err)
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT pre"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_audit(route,outcome) VALUES ('fx','allowed')`); err == nil {
		t.Fatal("down must restore the 000067 route allowlist")
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pre"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, up); err != nil || !exists() {
		t.Fatalf("up after down: %v", err)
	}
	for _, route := range []string{"me", "logout", "fx"} {
		if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_audit(route,outcome) VALUES ($1,'allowed')`, route); err != nil {
			t.Fatalf("route %s after up: %v", route, err)
		}
	}
	var grants string
	if err := tx.QueryRow(ctx, `SELECT coalesce(relacl::text,'') FROM pg_class WHERE oid='public.platform_admin_sessions'::regclass`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if grants == "" {
		t.Fatalf("session grants after up: %q", grants)
	}
}
