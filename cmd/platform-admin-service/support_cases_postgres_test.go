package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func requireM4AdminPostgres(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if os.Getenv(key) != "" {
			continue
		}
		if os.Getenv("LIVENTO_M4_REQUIRE_POSTGRES") == "1" {
			t.Fatal("BLOCKED_BY_ENV: missing isolated PostgreSQL harness; no integration PASS")
		}
		t.Skip("BLOCKED_BY_ENV: run the disposable PostgreSQL harness; no integration proof")
	}
}

// This test builds a fresh database from the actual files, rather than trusting
// that a pre-migrated fixture happens to resemble migration 74. It only connects
// after the existing disposable-target guard validates both effective pgx DSNs.
func TestM4SupportPostgresMigrationChainRoundTrip(t *testing.T) {
	requireM4AdminPostgres(t, "LIVENTO_028_TEST_DATABASE_URL", "LIVENTO_028_TEST_MIGRATION_DATABASE_URL")
	config, err := validateA4MigrationTarget(os.Getenv("LIVENTO_028_TEST_MIGRATION_DATABASE_URL"), os.Getenv("LIVENTO_028_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("M4 migration chain requires validated disposable loopback targets")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	control, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("M4 control pool configuration invalid")
	}
	defer control.Close()
	database := "livento_m4_chain_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{database}.Sanitize()
	if _, err = control.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatalf("create isolated chain database: %v", err)
	}
	digest := sha256.Sum256([]byte(database))
	suffix := hex.EncodeToString(digest[:])[:16]
	// Only this test's fresh database and database-scoped NOLOGIN roles are removed.
	// Nothing in either supplied harness database is dropped or downgraded.
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		cleanupPool, e := pgxpool.NewWithConfig(cleanupCtx, config.Copy())
		if e != nil {
			t.Error("chain cleanup configuration invalid")
			return
		}
		defer cleanupPool.Close()
		if _, e = cleanupPool.Exec(cleanupCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); e != nil {
			t.Errorf("chain fixture cleanup: %v", e)
			return
		}
		for _, prefix := range []string{"platform_admin_read_", "platform_admin_audit_", "platform_admin_view_"} {
			if _, e = cleanupPool.Exec(cleanupCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{prefix + suffix}.Sanitize()); e != nil {
				t.Errorf("chain role cleanup: %v", e)
			}
		}
	})
	freshConfig := config.Copy()
	freshConfig.ConnConfig.Database = database
	db, err := pgxpool.NewWithConfig(ctx, freshConfig)
	if err != nil {
		t.Fatal("fresh chain pool configuration invalid")
	}
	defer db.Close()
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	apply := func(name string) {
		t.Helper()
		tx, e := db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		if _, e = tx.Exec(ctx, a2MigrationSQL(t, name)); e != nil {
			t.Fatalf("actual migration %s: %v", name, e)
		}
		if e = tx.Commit(ctx); e != nil {
			t.Fatalf("commit migration %s: %v", name, e)
		}
	}
	next := 1
	for _, file := range files {
		name := filepath.Base(file)
		match := migrationFileName.FindStringSubmatch(name)
		if match == nil {
			t.Fatalf("invalid migration filename %s", name)
		}
		number, _ := strconv.Atoi(match[1])
		if number > 74 {
			continue
		}
		if number != next {
			t.Fatalf("migration chain duplicate/gap: got %d want %d", number, next)
		}
		if number == 74 {
			if name != "000074_customer_support_cases.up.sql" {
				t.Fatal("M4 must own migration 74")
			}
			var helper string
			if err = db.QueryRow(ctx, `SELECT pg_get_functiondef('public.platform_admin_audit_append_only()'::regprocedure)`).Scan(&helper); err != nil || !strings.Contains(helper, "RAISE EXCEPTION 'platform admin audit is append-only'") {
				t.Fatal("append-only helper missing before migration 74")
			}
		}
		apply(name)
		next++
	}
	if next != 75 {
		t.Fatalf("chain stopped at %d", next-1)
	}
	assertViews := func() {
		t.Helper()
		for _, view := range []string{"platform_admin_support_cases_v1", "platform_admin_support_events_v1"} {
			rows, e := db.Query(ctx, "SELECT * FROM public."+view+" LIMIT 0")
			if e != nil {
				t.Fatal(e)
			}
			rows.Close()
			assertA2ViewACL(t, ctx, db, view, "platform_admin_view_"+suffix, "platform_admin_read_"+suffix)
		}
	}
	assertViews()
	apply("000074_customer_support_cases.down.sql")
	var absent bool
	if err = db.QueryRow(ctx, `SELECT to_regclass('public.customer_support_cases') IS NULL AND to_regclass('public.customer_support_case_events') IS NULL AND to_regclass('public.customer_support_command_receipts') IS NULL AND to_regclass('public.platform_admin_support_cases_v1') IS NULL AND to_regclass('public.platform_admin_support_events_v1') IS NULL AND to_regprocedure('public.platform_admin_audit_append_only()') IS NOT NULL`).Scan(&absent); err != nil || !absent {
		t.Fatal("74 down did not remove only its support schema and retain the shared helper")
	}
	apply("000074_customer_support_cases.up.sql")
	assertViews()
	for _, name := range a2RoundTripDown {
		apply(name)
	}
	for _, name := range a2RoundTripUp {
		apply(name)
	}
	assertViews()
	// The chain stops at 000074, but the A2 replay above re-applies 75, 76, 81, 105 and 111, so their projections exist
	// too. Check every runtime projection except those created only by migrations this database never applies (89, 111 —
	// which skips itself without the unit schema — and the OC3 finance views of 121), so coverage of 75/81/105 is kept.
	notApplied := map[string]bool{
		"platform_admin_business_credit_lots_v1":   true, // 000089
		"platform_admin_unit_sales_v1":             true, // 000111 (skips itself here)
		"platform_admin_unit_usage_v1":             true, // 000111 (skips itself here)
		"platform_admin_finance_movements_v1":      true, // 000121
		"platform_admin_finance_claims_v1":         true, // 000121
		"platform_admin_finance_review_items_v1":   true, // 000121
		"platform_admin_finance_receipts_v1":       true, // 000121
		"platform_admin_finance_tenant_classes_v1": true, // 000121
	}
	checked := 0
	for _, view := range safeViews {
		if notApplied[view] {
			continue
		}
		if _, err := db.Exec(ctx, "SELECT * FROM public."+view+" LIMIT 0"); err != nil {
			t.Fatalf("A2 replay broke %s: %v", view, err)
		}
		checked++
	}
	if checked != len(safeViews)-len(notApplied) {
		t.Fatalf("every skipped projection must be in the runtime allowlist: checked %d of %d", checked, len(safeViews))
	}
	// The historical M1-M4 projections must exist by name as well (pinned by Codex #224).
	historicalViews := [...]string{
		// 000051 and 000052
		"platform_admin_events_v1",
		"platform_admin_snapshot_v1",
		"platform_admin_merchants_v1",
		"platform_admin_business_cohorts_v1",
		"platform_admin_business_lives_v1",
		"platform_admin_business_credits_v1",
		// 000062
		"platform_admin_customers_v1",
		"platform_admin_customer_memberships_v1",
		"platform_admin_revenue_v1",
		"platform_admin_revenue_by_plan_v1",
		"platform_admin_revenue_by_merchant_v1",
		"platform_admin_growth_v1",
		"platform_admin_audit_summary_v1",
		// 000066
		"platform_admin_feedback_v1",
		"platform_admin_survey_eligible_v1",
		// 000072 through 000074
		"platform_admin_business_profiles_v1",
		"platform_admin_workspace_context_v1",
		"platform_admin_customer_support_context_v1",
		"platform_admin_business_executions_v1",
		"platform_admin_support_cases_v1",
		"platform_admin_support_events_v1",
	}
	for _, view := range historicalViews {
		if _, err := db.Exec(ctx, "SELECT * FROM public."+view+" LIMIT 0"); err != nil {
			t.Fatalf("A2 replay broke %s: %v", view, err)
		}
	}
	t.Log("actual migrations 1..74 applied once; 74 down/up and dependent A2 down/up completed")
}

func TestM4SupportPostgresRestrictedReaderAndProjections(t *testing.T) {
	requireM4AdminPostgres(t, "LIVENTO_028_TEST_DATABASE_URL", "LIVENTO_028_TEST_READ_DATABASE_URL", "LIVENTO_028_TEST_AUDIT_DATABASE_URL")
	repo, admin := testPGRepo(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	user, tenant, id, conversation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := admin.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO public.users(id,email,password_hash) VALUES($1,'m4-private@invalid.test','TEST_ONLY')`, user)
	exec(`INSERT INTO public.tenants(id,name,slug,created_by) VALUES($1::uuid,'M4 workspace',($1::uuid)::text,$2::uuid)`, tenant, user)
	exec(`INSERT INTO public.tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	exec(`INSERT INTO public.support_conversations(id,user_id,guest_token_hash,email) VALUES($1,$2,decode(repeat('ab',32),'hex'),'m4-private@invalid.test')`, conversation, user)
	exec(`INSERT INTO public.support_messages(conversation_id,role,content,provider) VALUES($1,'customer','PRIVATE_SUPPORT_MESSAGE','PRIVATE_PROVIDER')`, conversation)
	exec(`INSERT INTO public.customer_support_cases(id,requester_id,tenant_id,conversation_id,category,priority,status,title,summary,internal_context,version,created_at,updated_at) VALUES($1,$2,$3,$4,'support','normal','new','Assistance requested','Review requested','Owner review',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`, id, user, tenant, conversation)
	exec(`INSERT INTO public.customer_support_case_events(case_id,version,kind,operator_subject,session_jti,status,priority,resolution_code,created_at) VALUES($1,1,'create',$2,$3,'new','normal','',CURRENT_TIMESTAMP)`, id, operatorSubject, uuid.NewString())
	columns := map[string][]string{
		"platform_admin_support_cases_v1":  {"id", "requester_id", "tenant_id", "inquiry_id", "conversation_id", "feedback_id", "category", "priority", "status", "assignee", "title", "summary", "internal_context", "version", "created_at", "updated_at", "resolved_at", "resolution_code", "resolution_summary"},
		"platform_admin_support_events_v1": {"case_id", "version", "kind", "operator_subject", "status", "priority", "assignee", "resolution_code", "created_at"},
	}
	for view, want := range columns {
		rows, e := repo.read.Query(ctx, "SELECT * FROM public."+view+" LIMIT 0")
		if e != nil {
			t.Fatal(e)
		}
		var actual []string
		for _, field := range rows.FieldDescriptions() {
			actual = append(actual, field.Name)
		}
		rows.Close()
		if !reflect.DeepEqual(actual, want) {
			t.Fatalf("support projection columns drifted: %s: %v", view, actual)
		}
		for _, column := range actual {
			for _, forbidden := range []string{"email", "phone", "message", "guest_token", "provider", "payload", "session_jti"} {
				if strings.Contains(column, forbidden) {
					t.Fatalf("support projection exposes %s", column)
				}
			}
		}
	}
	// Real statements, including zero-row UPDATE/DELETE, must fail with 42501.
	// RLS filtering alone would silently return no rows and cannot satisfy this.
	denied := func(sql string) {
		t.Helper()
		_, e := repo.read.Exec(ctx, sql)
		var p *pgconn.PgError
		if !errors.As(e, &p) || p.Code != "42501" {
			t.Fatalf("reader statement must be denied by privileges: %s: %v", sql, e)
		}
	}
	for _, table := range []string{"customer_support_cases", "customer_support_case_events", "customer_support_command_receipts", "customer_feedback", "customer_inquiries", "customer_contact_profiles", "support_conversations", "support_messages"} {
		denied("SELECT * FROM public." + table + " LIMIT 0")
		denied("DELETE FROM public." + table + " WHERE false")
		denied("TRUNCATE public." + table)
		var writable bool
		if e := repo.read.QueryRow(ctx, `SELECT has_table_privilege(current_user,$1,'INSERT') OR has_any_column_privilege(current_user,$1,'INSERT') OR has_any_column_privilege(current_user,$1,'UPDATE')`, "public."+table).Scan(&writable); e != nil || writable {
			t.Fatalf("reader source write grant: %s: %v", table, e)
		}
	}
	denied("SELECT email FROM public.users LIMIT 0")
	for _, view := range []string{"platform_admin_support_cases_v1", "platform_admin_support_events_v1"} {
		denied("DELETE FROM public." + view + " WHERE false")
		denied("UPDATE public." + view + " SET priority='urgent' WHERE false")
	}
	q := supportQuery{Limit: 25, RequesterID: user}
	page, e := repo.SupportQueue(ctx, q)
	if e != nil || len(page.Items) != 1 || page.Items[0].ID != id {
		t.Fatalf("restricted queue: %v", e)
	}
	detail, e := repo.SupportDetail(ctx, id)
	if e != nil || detail.Title != "Assistance requested" {
		t.Fatalf("restricted detail: %v", e)
	}
	history, e := repo.SupportHistory(ctx, id, q)
	if e != nil || len(history.Items) != 1 || history.Items[0].Version != 1 {
		t.Fatalf("restricted history: %v", e)
	}
	summary, e := repo.SupportSummary(ctx, q)
	if e != nil || summary.Total != 1 || summary.New != 1 {
		t.Fatalf("restricted summary: %v", e)
	}
	for _, out := range []any{page, detail, history, summary} {
		raw, e := json.Marshal(out)
		if e != nil {
			t.Fatal(e)
		}
		for _, private := range []string{"m4-private@invalid.test", "PRIVATE_SUPPORT_MESSAGE", "PRIVATE_PROVIDER", "guest_token", "session_jti", "provider_payload"} {
			if strings.Contains(string(raw), private) {
				t.Fatal("private source content leaked into support projection")
			}
		}
	}
	for _, out := range []any{page, history} {
		raw, _ := json.Marshal(out)
		for _, textField := range []string{"title", "summary", "internal_context", "resolution_summary"} {
			if strings.Contains(string(raw), `"`+textField+`"`) {
				t.Fatalf("queue/history contains text field %s", textField)
			}
		}
	}
}
