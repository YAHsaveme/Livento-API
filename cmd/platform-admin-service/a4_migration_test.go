package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestA4PostgresWindowConstraints(t *testing.T) {
	_, admin := testPGRepo(t)
	ctx := context.Background()
	for _, route := range append(append([]string{}, a4Routes...), "dashboard", "unknown") {
		t.Run(route, func(t *testing.T) {
			tx, err := admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			max := 366
			if route == "dashboard" || route == "unknown" {
				max = 31
			}
			cases := []struct {
				name, fields string
				accepted     bool
			}{
				{"null", "NULL,NULL,NULL,NULL", true},
				{"boundary", fmt.Sprintf("'2025-01-01'::timestamptz,'2025-01-01'::timestamptz + interval '%d days',100,10000", max), true},
				{"over", fmt.Sprintf("'2025-01-01'::timestamptz,'2025-01-01'::timestamptz + interval '%d days',1,0", max+1), false},
				{"equal", "'2025-01-01','2025-01-01',1,0", false},
				{"reversed", "'2025-01-02','2025-01-01',1,0", false},
				{"limit_zero", "'2025-01-01','2025-01-02',0,0", false},
				{"limit_over", "'2025-01-01','2025-01-02',101,0", false},
				{"offset_negative", "'2025-01-01','2025-01-02',1,-1", false},
				{"offset_over", "'2025-01-01','2025-01-02',1,10001", false},
			}
			// All fourteen partial NULL masks must fail, including single missing fields.
			for mask := 1; mask < 15; mask++ {
				fields := []string{"'2025-01-01'", "'2025-01-02'", "1", "0"}
				for i := range fields {
					if mask&(1<<i) != 0 {
						fields[i] = "NULL"
					}
				}
				cases = append(cases, struct {
					name, fields string
					accepted     bool
				}{fmt.Sprintf("partial_%d", mask), strings.Join(fields, ","), false})
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					if _, err := tx.Exec(ctx, "SAVEPOINT window_check"); err != nil {
						t.Fatal(err)
					}
					_, err := tx.Exec(ctx, "INSERT INTO public.platform_admin_audit(route,outcome,window_from,window_to,page_limit,page_offset) VALUES ($1,'allowed',"+tc.fields+")", route)
					if tc.accepted && err != nil {
						t.Errorf("valid window rejected: %v", err)
					}
					if !tc.accepted {
						var pgerr *pgconn.PgError
						if !errors.As(err, &pgerr) || pgerr.Code != "23514" {
							t.Errorf("want CHECK violation, got %v", err)
						}
					}
					if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT window_check"); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestA4PostgresDownWindowEvidence(t *testing.T) {
	testPGRepo(t)
	// Later routes retain valid audit rows in the shared HTTP database. The
	// pre-A4 downgrade rejects those at its route CHECK before it reaches this
	// test's long-window row. Use the dedicated migration database, as the A4
	// round-trip proof does, to exercise the window guard without altering or
	// depending on unrelated HTTP audit history.
	admin := testA4MigrationPool(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Isolate the window guard from the route guard: temporarily restore the
	// pre-A4 route CHECK as NOT VALID, then add long business-window evidence.
	if _, err := tx.Exec(ctx, `ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO public.platform_admin_audit(route,outcome,window_from,window_to,page_limit,page_offset) VALUES ('overview','allowed','2025-01-01','2025-02-02',1,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE public.platform_admin_audit ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('dashboard','unknown')) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	var before, after int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.platform_admin_audit`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT down_check"); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, a2MigrationSQL(t, "000063_platform_admin_business_routes_audit.down.sql"))
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "23514" || pgerr.ConstraintName != "platform_admin_audit_check" {
		t.Fatalf("down must reject long evidence at window CHECK: %v", err)
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT down_check"); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.platform_admin_audit`).Scan(&after); err != nil || before != after {
		t.Fatalf("down lost rows: %d -> %d: %v", before, after, err)
	}
	// Failed ALTER leaves the permissive A4 window constraint in place.
	if _, err := tx.Exec(ctx, `ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO public.platform_admin_audit(route,outcome,window_from,window_to,page_limit,page_offset) VALUES ('users','allowed','2025-01-01','2026-01-02',1,0)`); err != nil {
		t.Fatalf("failed down changed window CHECK: %v", err)
	}
}

func TestA4MigrationScope(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		sql := a2MigrationSQL(t, "000063_platform_admin_business_routes_audit."+direction+".sql")
		upper := strings.ToUpper(sql)
		for _, forbidden := range []string{"DELETE", "TRUNCATE", "DROP TABLE", "DROP TRIGGER", "DROP FUNCTION", "CREATE INDEX", "CASCADE", "UPDATE ", "GRANT", "REVOKE"} {
			if strings.Contains(upper, forbidden) {
				t.Fatalf("scope: %s", forbidden)
			}
		}
		if !strings.Contains(sql, "platform_admin_audit_route_check") || !strings.Contains(sql, "'dashboard'") || !strings.Contains(sql, "'unknown'") {
			t.Fatal("missing prior constraint")
		}
		for _, route := range a4Routes {
			if direction == "up" && !strings.Contains(sql, "'"+route+"'") {
				t.Fatalf("missing %s", route)
			}
		}
	}
}

func TestA4MigrationTargetGuard(t *testing.T) {
	// Keep the pure guard regression independent of operator libpq settings.
	for _, key := range []string{"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGAPPNAME", "PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLSNI", "PGSSLROOTCERT", "PGSSLPASSWORD", "PGSSLNEGOTIATION", "PGTARGETSESSIONATTRS", "PGSERVICE", "PGSERVICEFILE", "PGTZ", "PGOPTIONS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION", "PGCHANNELBINDING", "PGREQUIREAUTH"} {
		t.Setenv(key, "")
	}
	const migration = "postgres://postgres:guard-fixture@127.0.0.1:55432/livento_028_migration_verify?sslmode=disable"
	const shared = "postgres://postgres:guard-fixture@127.0.0.1:55432/livento_028_verify?sslmode=disable"
	cases := []struct {
		name, migration, shared string
		accept                  bool
		effectiveDatabase       string
	}{
		{"dedicated", migration, shared, true, "livento_028_migration_verify"},
		{"postgresql_scheme", strings.Replace(migration, "postgres:", "postgresql:", 1), strings.Replace(shared, "postgres:", "postgresql:", 1), true, "livento_028_migration_verify"},
		{"dbname_shared_matching_queries", migration + "&dbname=livento_028_verify", shared + "&dbname=livento_028_verify", false, "livento_028_verify"},
		{"database_shared_matching_queries", migration + "&database=livento_028_verify", shared + "&database=livento_028_verify", false, "livento_028_verify"},
		{"dbname_other_matching_queries", migration + "&dbname=other_db", shared + "&dbname=other_db", false, "other_db"},
		{"database_other_matching_queries", migration + "&database=other_db", shared + "&database=other_db", false, "other_db"},
		{"dbname_shared_migration_only", migration + "&dbname=livento_028_verify", shared, false, "livento_028_verify"},
		{"database_shared_migration_only", migration + "&database=livento_028_verify", shared, false, "livento_028_verify"},
		{"encoded_dbname_alias", migration + "&%64bname=livento_028_verify", shared + "&%64bname=livento_028_verify", false, "livento_028_verify"},
		{"empty_effective_database", migration + "&dbname=", shared + "&dbname=", false, ""},
		{"dedicated_alias_override", migration + "&dbname=livento_028_migration_verify", shared + "&dbname=livento_028_migration_verify", false, "livento_028_migration_verify"},
		{"shared_path", shared, shared, false, "livento_028_verify"},
		{"other_path", strings.Replace(migration, "livento_028_migration_verify", "other_db", 1), shared, false, "other_db"},
		{"missing_database_path", strings.Replace(migration, "/livento_028_migration_verify", "", 1), shared, false, ""},
		{"same_effective_dedicated_target", migration, migration, false, "livento_028_migration_verify"},
		{"shared_database_override", migration, shared + "&dbname=livento_028_migration_verify", false, "livento_028_migration_verify"},
		{"non_loopback", strings.Replace(migration, "127.0.0.1", "192.0.2.1", 1), shared, false, ""},
		{"other_loopback", strings.Replace(migration, "127.0.0.1", "127.0.0.2", 1), shared, false, ""},
		{"host_override_matching_queries", migration + "&host=192.0.2.1", shared + "&host=192.0.2.1", false, ""},
		{"host_override_migration_only", migration + "&host=192.0.2.1", shared, false, ""},
		{"host_fallback_override", migration + "&host=127.0.0.1,192.0.2.1", shared + "&host=127.0.0.1,192.0.2.1", false, ""},
		{"port_mismatch", strings.Replace(migration, ":55432/", ":55433/", 1), shared, false, ""},
		{"port_override_matching_queries", migration + "&port=55433", shared + "&port=55433", false, ""},
		{"missing_port", strings.Replace(migration, ":55432/", "/", 1), strings.Replace(shared, ":55432/", "/", 1), false, ""},
		{"user_mismatch", strings.Replace(migration, "postgres:guard", "other:guard", 1), shared, false, ""},
		{"user_override_matching_queries", migration + "&user=other", shared + "&user=other", false, ""},
		{"password_mismatch", strings.Replace(migration, "guard-fixture", "other-fixture", 1), shared, false, ""},
		{"password_override_matching_queries", migration + "&password=other-fixture", shared + "&password=other-fixture", false, ""},
		{"malformed_url", "postgres://%zz", shared, false, ""},
		{"malformed_shared_url", migration, "postgres://%zz", false, ""},
		{"malformed_query", migration + "&dbname=%zz", shared + "&dbname=%zz", false, ""},
		{"tls_mismatch", strings.Replace(migration, "sslmode=disable", "sslmode=require", 1), shared, false, ""},
		{"tls_prefer_matching_queries", strings.Replace(migration, "sslmode=disable", "sslmode=prefer", 1), strings.Replace(shared, "sslmode=disable", "sslmode=prefer", 1), false, ""},
		{"duplicate_sslmode", migration + "&sslmode=require", shared + "&sslmode=require", false, ""},
		{"missing_sslmode", strings.Replace(migration, "?sslmode=disable", "", 1), strings.Replace(shared, "?sslmode=disable", "", 1), false, ""},
		{"security_override", migration + "&require_auth=none", shared + "&require_auth=none", false, ""},
		{"session_options_override", migration + "&options=-csearch_path%3Dother", shared + "&options=-csearch_path%3Dother", false, ""},
		{"service_override", migration + "&service=untrusted&servicefile=missing", shared + "&service=untrusted&servicefile=missing", false, ""},
		{"fragment", migration + "#ignored", shared + "#ignored", false, ""},
		{"empty_migration", "", shared, false, ""},
		{"empty_shared", migration, "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Prove database/dbname are supported pgx overrides, without dialing.
			if tc.effectiveDatabase != "" || tc.name == "empty_effective_database" {
				parsed, err := pgxpool.ParseConfig(tc.migration)
				if err != nil || parsed.ConnConfig.Database != tc.effectiveDatabase {
					t.Fatal("regression fixture did not produce the expected effective pgx database")
				}
			}
			config, err := validateA4MigrationTarget(tc.migration, tc.shared)
			if (err == nil) != tc.accept {
				t.Fatalf("guard accepted=%t; want %t", err == nil, tc.accept)
			}
			if err == nil && (config == nil || config.ConnConfig.Database != "livento_028_migration_verify") {
				t.Fatal("accepted config must target only the dedicated migration database")
			}
			if err != nil && config != nil {
				t.Fatal("rejected target returned a usable config")
			}
		})
	}
}

func validateA4MigrationTarget(raw, sharedRaw string) (*pgxpool.Config, error) {
	// Only the disposable harness may supply this fresh schema boundary. Never
	// fall back to the HTTP database: its append-only history can legitimately
	// contain business windows incompatible with the pre-A4 downgrade.
	invalid := errors.New("A4 round-trip proof requires distinct disposable pgx targets with matching local connection settings")
	parse := func(raw, database string) (*pgxpool.Config, string, error) {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
			u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User == nil ||
			u.User.Username() != "postgres" || u.Path != "/"+database || u.Fragment != "" {
			return nil, "", invalid
		}
		password, present := u.User.Password()
		query, err := url.ParseQuery(u.RawQuery)
		// Reject overrides even when both URLs contain identical query text.
		// This harness supplies only sslmode=disable; no database/dbname alias,
		// endpoint, service-file, session, or security parameter is authorized.
		if err != nil || !present || password == "" || len(query) != 1 ||
			len(query["sslmode"]) != 1 || query.Get("sslmode") != "disable" {
			return nil, "", invalid
		}
		config, err := pgxpool.ParseConfig(raw)
		if err != nil {
			// pgx parse errors can include credentials. Return only a fixed error.
			return nil, "", invalid
		}
		c := config.ConnConfig
		// The effective pgx target, including canonicalized aliases and all
		// fallbacks, is the source of truth. Never validate one DSN then reparse
		// another when creating the pool.
		if c.Database != database || c.Host != "127.0.0.1" || c.Port == 0 ||
			c.User != "postgres" || c.Password != password || c.TLSConfig != nil ||
			len(c.Fallbacks) != 0 || len(c.RuntimeParams) != 0 {
			return nil, "", invalid
		}
		return config, u.Scheme, nil
	}
	migration, scheme, err := parse(raw, "livento_028_migration_verify")
	if err != nil {
		return nil, invalid
	}
	shared, sharedScheme, err := parse(sharedRaw, "livento_028_verify")
	if err != nil {
		return nil, invalid
	}
	m, s := migration.ConnConfig, shared.ConnConfig
	if m.Database == s.Database || scheme != sharedScheme || m.Host != s.Host ||
		m.Port != s.Port || m.User != s.User || m.Password != s.Password ||
		m.SSLNegotiation != s.SSLNegotiation || m.ChannelBinding != s.ChannelBinding ||
		m.RequireAuth != s.RequireAuth || m.MinProtocolVersion != s.MinProtocolVersion ||
		m.MaxProtocolVersion != s.MaxProtocolVersion || m.KerberosSrvName != s.KerberosSrvName ||
		m.KerberosSpn != s.KerberosSpn || m.ConnectTimeout != s.ConnectTimeout {
		return nil, invalid
	}
	return migration, nil
}

func testA4MigrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config, err := validateA4MigrationTarget(os.Getenv("LIVENTO_028_TEST_MIGRATION_DATABASE_URL"), os.Getenv("LIVENTO_028_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("A4 round-trip proof requires the separate disposable migration database; run scripts/test-platform-admin-postgres")
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal("isolated migration pool configuration invalid")
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestA4PostgresMigration(t *testing.T) {
	// Retain the shared runtime-role validation while executing all downgrade
	// and round-trip assertions exclusively on the isolated schema boundary.
	testPGRepo(t)
	admin := testA4MigrationPool(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Later migrations extend these checks. Compare A4's round trip at its
	// own schema boundary; transaction rollback restores the current checks.
	unwindAuditRoutes := func() {
		t.Helper()
		for _, name := range []string{
			"000071_platform_admin_contact_disclosure_audit.down.sql",
			"000070_platform_admin_sessions.down.sql",
			"000068_platform_admin_survey_route_audit.down.sql",
			"000067_platform_admin_feedback_routes_audit.down.sql",
			"000064_platform_admin_analytics_routes_audit.down.sql",
		} {
			if _, err := tx.Exec(ctx, a2MigrationSQL(t, name)); err != nil {
				t.Fatalf("unwind later audit routes: %v", err)
			}
		}
	}
	unwindAuditRoutes()
	var before int64
	// Compare constraints, ACLs and append-only trigger definitions after a failed
	// down and a compatible down/up, not just the retained evidence count.
	const metadataSQL = `SELECT jsonb_build_object(
		'checks', (SELECT jsonb_object_agg(conname,pg_get_constraintdef(oid)) FROM pg_constraint WHERE conrelid='public.platform_admin_audit'::regclass),
		'acl', (SELECT relacl::text FROM pg_class WHERE oid='public.platform_admin_audit'::regclass),
		'triggers', (SELECT jsonb_object_agg(tgname,pg_get_triggerdef(oid)) FROM pg_trigger WHERE tgrelid='public.platform_admin_audit'::regclass AND NOT tgisinternal))::text`
	var originalMetadata, currentMetadata string
	if err := tx.QueryRow(ctx, metadataSQL).Scan(&originalMetadata); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM public.platform_admin_audit").Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, route := range a4Routes {
		if _, err := tx.Exec(ctx, "INSERT INTO public.platform_admin_audit(route,outcome) VALUES ($1,'allowed')", route); err != nil {
			t.Fatalf("route %s: %v", route, err)
		}
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT rollback_check"); err != nil {
		t.Fatal(err)
	}
	down := a2MigrationSQL(t, "000063_platform_admin_business_routes_audit.down.sql")
	if _, err := tx.Exec(ctx, down); err == nil {
		t.Fatal("rollback accepted incompatible rows")
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT rollback_check"); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM public.platform_admin_audit").Scan(&after); err != nil || after != before+5 {
		t.Fatalf("rows lost: %d %d %v", before, after, err)
	}
	if err := tx.QueryRow(ctx, metadataSQL).Scan(&currentMetadata); err != nil || currentMetadata != originalMetadata {
		t.Fatalf("failed down changed metadata: %v", err)
	}
	for _, sql := range []string{"INSERT INTO public.platform_admin_audit(route,outcome) VALUES ('users/export','allowed')", "UPDATE public.platform_admin_audit SET route='unknown'", "DELETE FROM public.platform_admin_audit", "TRUNCATE public.platform_admin_audit"} {
		if _, err := tx.Exec(ctx, "SAVEPOINT forbidden"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, sql); err == nil {
			t.Fatalf("accepted: %s", sql)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT forbidden"); err != nil {
			t.Fatal(err)
		}
	}
	// Remove only this transaction's fixtures by rollback; existing rows are untouched.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err = admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	unwindAuditRoutes()
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("compatible rollback: %v", err)
	}
	if _, err := tx.Exec(ctx, a2MigrationSQL(t, "000063_platform_admin_business_routes_audit.up.sql")); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM public.platform_admin_audit").Scan(&after); err != nil || after != before {
		t.Fatalf("round trip rows: %d %d %v", before, after, err)
	}
	if err := tx.QueryRow(ctx, metadataSQL).Scan(&currentMetadata); err != nil || currentMetadata != originalMetadata {
		t.Fatalf("down/up changed metadata: %v", err)
	}
}

func TestA4PostgresHTTP(t *testing.T) {
	repo, admin := testPGRepo(t)
	c := testConfig()
	token := adminToken(t, c)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, route := range a4Routes {
		for _, days := range []int{1, 366} {
			t.Run(route+"/"+strconv.Itoa(days)+"days", func(t *testing.T) {
				values := url.Values{"from": {now.Add(-time.Duration(days) * 24 * time.Hour).Format(time.RFC3339Nano)}, "to": {now.Format(time.RFC3339Nano)}, "limit": {"2"}, "offset": {"3"}, "search": {"a4-private-search@invalid.test"}, "state": {"active"}, "plan": {"a4-private-plan"}}
				// These A3 aggregate methods intentionally reject customer identity filters.
				if route == "audit-security" || route == "revenue" {
					values.Del("search")
					values.Del("state")
				}
				if route == "audit-security" || route == "revenue" {
					values.Del("plan")
				}
				w := request(newHandler(c, repo, func() time.Time { return now }), "GET", adminPrefix+route+"?"+values.Encode(), token)
				if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("real HTTP %d-day window: %d %s", days, w.Code, w.Body.String())
				}
				assertA4NoCredentials(t, json.RawMessage(w.Body.Bytes()))
				var count int
				if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM public.platform_admin_audit WHERE subject_id=$1 AND route=$2 AND outcome='allowed' AND window_from=$3 AND window_to=$4 AND page_limit=2 AND page_offset=3`, operatorSubject, route, now.Add(-time.Duration(days)*24*time.Hour), now).Scan(&count); err != nil || count < 1 {
					t.Fatalf("durable normalized audit: %d %v", count, err)
				}
			})
		}
	}
}
