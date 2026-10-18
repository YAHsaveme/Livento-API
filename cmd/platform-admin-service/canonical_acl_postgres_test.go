package main

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// This remains a mandatory host-backed gate: static ACL contracts alone do not
// certify PostgreSQL's effective privileges or replay/clean-install equivalence.
func TestCanonicalSessionsDefaultACLPostgres(t *testing.T) {
	testPGRepo(t)
	db := testA4MigrationPool(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	probe := "admin100_probe_" + uuid.NewString()[:8]
	exec(a2MigrationSQL(t, "000069_platform_admin_sessions.down.sql"))
	exec("CREATE ROLE " + pgIdent(probe) + " NOLOGIN")
	exec("ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO " + pgIdent(probe))
	exec(a2MigrationSQL(t, "000069_platform_admin_sessions.up.sql"))
	assertNoGrants := func() {
		t.Helper()
		var unsafe bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1,'public.platform_admin_sessions','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege($1,'public.platform_admin_sessions','SELECT,INSERT,UPDATE,REFERENCES')`, probe).Scan(&unsafe); err != nil || unsafe {
			t.Fatalf("unrelated default-ACL role retains session access: unsafe=%v err=%v", unsafe, err)
		}
	}
	assertNoGrants()
	exec("GRANT SELECT (subject_id), UPDATE (expires_at) ON public.platform_admin_sessions TO " + pgIdent(probe))
	exec("GRANT SELECT (subject_id) ON public.platform_admin_sessions TO PUBLIC")
	exec(a2MigrationSQL(t, "000069_platform_admin_sessions.up.sql"))
	assertNoGrants()
}
