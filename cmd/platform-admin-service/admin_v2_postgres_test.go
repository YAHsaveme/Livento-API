package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var a2Columns = map[string]string{
	"platform_admin_customers_v1":            "user_id, full_name, email, is_active, signup_at, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at, email_masked, phone_masked, has_email, has_phone",
	"platform_admin_customer_memberships_v1": "user_id, tenant_id, workspace_name, role, joined_at",
	"platform_admin_revenue_v1":              "order_id, user_id, merchant_id, plan_id, plan_code, status, amount_vnd, currency, created_at, paid_at",
	"platform_admin_revenue_by_plan_v1":      "bucket_at, plan_id, plan_code, plan_name, paid_order_count, revenue_vnd",
	"platform_admin_revenue_by_merchant_v1":  "bucket_at, merchant_id, paid_order_count, revenue_vnd",
	"platform_admin_growth_v1":               "bucket_kind, bucket_at, new_users, new_workspaces",
	"platform_admin_audit_summary_v1":        "route, outcome, event_count, recorded_at",
}

// Appended to platform_admin_customers_v1 by migration 76, which also withdraws the raw email and phone
// columns from the reader and grants it these allowed columns instead of the whole view.
const a2IsolationColumns = ", email_masked, phone_masked, has_email, has_phone"
const a2ReaderCustomerColumns = "user_id, full_name, is_active, signup_at, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at" + a2IsolationColumns

var a2Grants = map[string]string{
	"users":                     "id, full_name, email, is_active, created_at",
	"customer_contact_profiles": "user_id, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at",
	"tenant_members":            "user_id, tenant_id, role, joined_at",
	"tenants":                   "name",
	"customer_subscriptions":    "tenant_id, plan_id, status, current_period_start, current_period_end",
	"service_plans":             "id, code, name",
	"payment_orders":            "id, user_id, tenant_id, plan_id, status, amount_vnd, currency, created_at, paid_at",
	"platform_admin_audit":      "route, outcome, event_count, recorded_at",
}

func a2MigrationSQL(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", name))
	if err != nil {
		t.Fatal(err)
	}
	// Match psql's file input handling for migrations saved with a UTF-8 BOM.
	return strings.TrimPrefix(string(raw), "\uFEFF")
}

func TestAdminV2UpMigrationRestoresMigratorRole(t *testing.T) {
	sql := a2MigrationSQL(t, "000062_platform_admin_customer_business_views.up.sql")
	if strings.Contains(sql, "RESET ROLE;") {
		t.Fatal("up migration must restore the captured migrator role, not session_user")
	}
	if !strings.Contains(sql, "EXECUTE format('SET ROLE %I', migrator);") {
		t.Fatal("up migration must explicitly return to migrator after owner ACL work")
	}
}
func TestAdminV2RollbackAuthorization(t *testing.T) {
	sql := a2MigrationSQL(t, "000062_platform_admin_customer_business_views.down.sql")
	grant := strings.Index(sql, "GRANT %I TO %I WITH SET TRUE', owner_role, migrator")
	drop := strings.Index(sql, "DROP VIEW IF EXISTS")
	setOwner := strings.Index(sql, "SET ROLE %I', owner_role")
	setMigrator := strings.Index(sql, "SET ROLE %I', migrator")
	firstRevoke := strings.Index(sql, "REVOKE SELECT (")
	revokeColumns := strings.LastIndex(sql, "REVOKE SELECT (")
	revokeRole := strings.Index(sql, "REVOKE %I FROM %I', owner_role, migrator")
	if grant < 0 || drop <= grant || revokeColumns <= drop || revokeRole <= revokeColumns {
		t.Error("rollback must temporarily grant owner SET membership before dropping views and revoke it after cleanup")
	}
	if setOwner <= grant || setOwner >= drop || setMigrator <= drop || setMigrator >= firstRevoke {
		t.Error("rollback must explicitly act as owner for drops and restore migrator for source cleanup")
	}
	if !strings.Contains(sql, "migrator text := current_user;") || strings.Index(sql, "DO $mig$") > drop {
		t.Error("rollback authorization and drops must share the migrator DO block")
	}
	for _, forbidden := range []string{"CASCADE", "DROP TABLE", "DROP ROLE", "DELETE FROM", "TRUNCATE", "COMMIT;"} {
		if strings.Contains(sql, forbidden) {
			t.Errorf("unsafe rollback operation: %s", forbidden)
		}
	}
}

func TestAdminV2ExclusiveViewACLContract(t *testing.T) {
	sql := a2MigrationSQL(t, "000062_platform_admin_customer_business_views.up.sql")
	for _, fragment := range []string{
		"aclexplode(c.relacl)", "c.oid = to_regclass('public.' || view_name)",
		"acl.grantee <> owner_role::regrole", "REVOKE ALL ON public.%I FROM %I",
		"view_name, acl_role", "GRANT SELECT ON public.%I TO %I', view_name, reader_role",
	} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("missing default/custom ACL normalization: %s", fragment)
		}
	}
	if strings.Index(sql, "aclexplode(c.relacl)") < strings.Index(sql, "SET ROLE %I', owner_role") {
		t.Error("ACL cleanup must run as view owner")
	}
}

func TestAdminV2PriorViewAndGrantCompatibility(t *testing.T) {
	prior := map[string]map[string]bool{}
	files := map[string][]string{
		"000051_platform_admin_read_model.up.sql":       {"platform_admin_events_v1", "platform_admin_snapshot_v1", "platform_admin_merchants_v1"},
		"000052_platform_admin_business_metrics.up.sql": {"platform_admin_business_cohorts_v1", "platform_admin_business_lives_v1", "platform_admin_business_credits_v1"},
	}
	grantRE := regexp.MustCompile(`GRANT SELECT \(([^)]+)\) ON public\.([a-z_]+) TO %I', owner_role`)
	for file, views := range files {
		sql := a2MigrationSQL(t, file)
		loop := regexp.MustCompile(`(?s)FOREACH (tbl|view_name) IN ARRAY ARRAY\[([^]]+)\] LOOP\s+EXECUTE format\('ALTER VIEW public\.%I OWNER TO %I', (tbl|view_name), owner_role\)`).FindStringSubmatch(sql)
		if len(loop) != 4 || loop[1] != loop[3] {
			t.Fatalf("%s lacks owner-transfer loop", file)
		}
		for _, view := range views {
			if !strings.Contains(sql, "CREATE VIEW public."+view+" WITH (security_barrier = true) AS") || !strings.Contains(loop[2], "'"+view+"'") {
				t.Errorf("pre-A2 view must be barrier and owner-transferred: %s", view)
			}
		}
		grants := grantRE.FindAllStringSubmatch(sql, -1)
		if len(grants) == 0 {
			t.Fatalf("no explicit grants parsed from %s", file)
		}
		for _, grant := range grants {
			if prior[grant[2]] == nil {
				prior[grant[2]] = map[string]bool{}
			}
			for _, column := range strings.Split(grant[1], ", ") {
				prior[grant[2]][column] = true
			}
		}
	}
	down := a2MigrationSQL(t, "000062_platform_admin_customer_business_views.down.sql")
	revokes := regexp.MustCompile(`REVOKE SELECT \(([^)]+)\) ON public\.([a-z_]+) FROM %I', owner_role`).FindAllStringSubmatch(down, -1)
	if len(revokes) != len(a2Grants) {
		t.Fatal("rollback grant parse count differs")
	}
	for _, revoke := range revokes {
		for _, column := range strings.Split(revoke[1], ", ") {
			if prior[revoke[2]][column] {
				t.Errorf("rollback revokes prior grant: %s.%s", revoke[2], column)
			}
		}
	}
	// The sole shared table has disjoint grants: 52=id/created_at, A2=name.
	if !prior["tenants"]["id"] || !prior["tenants"]["created_at"] || prior["tenants"]["name"] || a2Grants["tenants"] != "name" {
		t.Error("tenants disjoint-column contract changed")
	}
}

func TestAdminV2SubscriptionRoleContract(t *testing.T) {
	sql := a2MigrationSQL(t, "000062_platform_admin_customer_business_views.up.sql")
	if !strings.Contains(sql, "'role', m.role") || !strings.Contains(sql, "ORDER BY m.tenant_id, s.current_period_start DESC NULLS LAST, s.plan_id") {
		t.Error("subscriptions require membership role and deterministic ordering")
	}
}

func TestAdminV2SafeViews(t *testing.T) {
	approved := map[string]bool{
		"platform_admin_events_v1": true, "platform_admin_snapshot_v1": true, "platform_admin_merchants_v1": true,
		"platform_admin_business_cohorts_v1": true, "platform_admin_business_lives_v1": true, "platform_admin_business_credits_v1": true,
		"platform_admin_business_executions_v1":  true, // MVP M2, migration 000073
		"platform_admin_business_credit_lots_v1": true, // Expiry-aware wallet snapshot, migration 000089
		"platform_admin_feedback_v1":             true, "platform_admin_survey_eligible_v1": true,
		"platform_admin_business_profiles_v1": true, "platform_admin_workspace_context_v1": true, "platform_admin_customer_support_context_v1": true,
		"platform_admin_support_cases_v1": true, "platform_admin_support_events_v1": true,
		"platform_admin_email_outbox_v1":  true, // latest operations, migration 000075
		"platform_admin_session_costs_v1": true, // session costs, migration 000081
		"platform_admin_audit_rows_v1":    true, // row-level access log, migration 000104
		"platform_admin_unit_sales_v1":    true, // units granted per paid order, migration 000111
		"platform_admin_unit_usage_v1":    true, // net unit wallet consumption, migration 000111
		// OC3 finance foundation, migration 000121: masked movements, claims, review items, receipts metadata, tenant classes.
		"platform_admin_finance_movements_v1": true, "platform_admin_finance_claims_v1": true, "platform_admin_finance_review_items_v1": true,
		"platform_admin_finance_receipts_v1": true, "platform_admin_finance_tenant_classes_v1": true,
	}
	for view := range a2Columns {
		approved[view] = true
	}
	if len(safeViews) != len(approved) {
		t.Error("safeViews must contain exactly the approved projections")
	}
	seen := map[string]bool{}
	for _, view := range safeViews {
		if !approved[view] || seen[view] {
			t.Errorf("unapproved or duplicate safe view: %s", view)
		}
		seen[view] = true
	}
	for view := range a2Columns {
		if !slices.Contains(safeViews, view) {
			t.Errorf("required safe view absent: %s", view)
		}
	}
	for _, table := range []string{"users", "payment_orders", "customer_contact_profiles", "refresh_tokens", "payment_webhook_events"} {
		if slices.Contains(safeViews, table) {
			t.Errorf("unsafe source allowed: %s", table)
		}
	}
}

func TestAdminV2MigrationContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000062_platform_admin_customer_business_views.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sql := string(raw)
	for view, columns := range a2Columns {
		// Migration 76 appends the privacy-safe columns; 62 still creates the original contract.
		columns = strings.TrimSuffix(columns, a2IsolationColumns)
		want := "CREATE VIEW public." + view + " (" + columns + ") WITH (security_barrier = true) AS"
		if !strings.Contains(sql, want) {
			t.Errorf("missing explicit barrier/columns: %s", view)
		}
		if !strings.Contains(sql, "'"+view+"'") {
			t.Errorf("view missing owner/reader loop: %s", view)
		}
	}
	for table, columns := range a2Grants {
		if !strings.Contains(sql, "GRANT SELECT ("+columns+") ON public."+table+" TO %I', owner_role") {
			t.Errorf("missing explicit owner grant: %s", table)
		}
	}
	for _, forbidden := range []string{"password_hash", "google_id", "checkout_url", "provider_order_id", "provider_transaction_id", "idempotency_key", "payload", "subject_id", "support_messages", "refresh_tokens", "last_activity", "u.updated_at", "SELECT *", "GRANT ALL", "ALL TABLES", "BYPASSRLS", "live_credit", "auth_provider"} {
		if strings.Contains(sql, forbidden) {
			t.Errorf("forbidden migration input: %s", forbidden)
		}
	}
	grants := regexp.MustCompile(`GRANT SELECT ON public\.([^ ]+) TO %I', ([a-z_]+), ([a-z_]+)`).FindAllStringSubmatch(sql, -1)
	if len(grants) != 1 || grants[0][1] != "%I" || grants[0][2] != "view_name" || grants[0][3] != "reader_role" {
		t.Fatal("broad SELECT grant outside safe-view reader loop")
	}
	// Exact grant sets catch additional safe-looking columns/tables too, rather
	// than depending only on a denylist of known credential names.
	columnGrants := regexp.MustCompile(`GRANT SELECT \(([^)]+)\) ON public\.([a-z_]+) TO %I', owner_role`).FindAllStringSubmatch(sql, -1)
	if len(columnGrants) != len(a2Grants) || strings.Count(sql, "GRANT SELECT") != len(a2Grants)+1 {
		t.Fatal("unexpected SELECT grant count")
	}
	seen := map[string]bool{}
	for _, grant := range columnGrants {
		if seen[grant[2]] || a2Grants[grant[2]] != grant[1] {
			t.Fatalf("unapproved source grant: %s", grant[0])
		}
		seen[grant[2]] = true
	}
	loop := regexp.MustCompile(`FOREACH view_name IN ARRAY ARRAY\[([^]]+)\] LOOP`).FindStringSubmatch(sql)
	if len(loop) != 2 {
		t.Fatal("missing approved-view ownership/grant loop")
	}
	views := strings.Split(strings.ReplaceAll(loop[1], "'", ""), ",")
	if len(views) != len(a2Columns) || strings.Count(sql, "CREATE VIEW public.") != len(a2Columns) {
		t.Fatal("unexpected view count")
	}
	seen = map[string]bool{}
	for _, view := range views {
		if seen[view] || a2Columns[view] == "" {
			t.Fatalf("unapproved view grant: %s", view)
		}
		seen[view] = true
	}
	policies := regexp.MustCompile(`CREATE POLICY platform_admin_customer_business_select ON public\.([a-z_]+) FOR SELECT TO %I USING \(true\)', owner_role`).FindAllStringSubmatch(sql, -1)
	if len(policies) != 3 || strings.Count(sql, "CREATE POLICY") != 3 {
		t.Fatal("owner-only SELECT RLS policies required")
	}
	seen = map[string]bool{}
	for _, policy := range policies {
		seen[policy[1]] = true
	}
	for _, table := range []string{"tenant_members", "customer_subscriptions", "payment_orders"} {
		if !seen[table] {
			t.Errorf("missing RLS policy: %s", table)
		}
	}
	paidPredicate := "p.status='paid' AND p.paid_at IS NOT NULL AND isfinite(p.paid_at) AND p.paid_at >= p.created_at AND p.amount_vnd >= 1000 AND p.currency='VND'"
	if strings.Count(sql, paidPredicate) != 3 {
		t.Fatal("both revenue aggregates and last-paid timestamp require valid paid orders")
	}
	for _, fragment := range []string{
		"SELECT u.id, u.full_name, u.email, u.is_active, u.created_at",
		"LEFT JOIN public.customer_contact_profiles c ON c.user_id=u.id",
		"coalesce(c.survey_email_consent, 'unknown'), coalesce(c.survey_phone_consent, 'unknown')",
		"SELECT m.user_id, m.tenant_id, t.name, m.role, m.joined_at",
		"JOIN public.service_plans p ON p.id=s.plan_id WHERE m.user_id=u.id",
		"SELECT route, outcome, event_count, recorded_at FROM public.platform_admin_audit",
		"AND created_at <= CURRENT_TIMESTAMP",
		"NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)",
	} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("missing projection/security contract: %s", fragment)
		}
	}
	for _, fragment := range []string{"REVOKE ALL ON public.%I FROM PUBLIC", "ALTER VIEW public.%I OWNER TO %I", "REVOKE CREATE ON SCHEMA public FROM %I", "REVOKE %I FROM %I", "p.status='paid' AND p.paid_at IS NOT NULL", "interval '365 days'", "interval '119 months'", "AT TIME ZONE 'UTC'"} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("missing security/semantics: %s", fragment)
		}
	}
	down, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000062_platform_admin_customer_business_views.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for view := range a2Columns {
		if !strings.Contains(string(down), view) {
			t.Errorf("rollback misses %s", view)
		}
	}
	for table, columns := range a2Grants {
		if !strings.Contains(string(down), "REVOKE SELECT ("+columns+") ON public."+table+" FROM %I', owner_role") {
			t.Errorf("rollback misses column grant: %s", table)
		}
	}
	for _, table := range []string{"tenant_members", "customer_subscriptions", "payment_orders"} {
		if !strings.Contains(string(down), "DROP POLICY IF EXISTS platform_admin_customer_business_select ON public."+table) {
			t.Errorf("rollback misses policy: %s", table)
		}
	}
	for _, forbidden := range []string{"CASCADE", "DROP TABLE", "DROP ROLE", "DELETE FROM", "TRUNCATE", "platform_admin_audit_append_only"} {
		if strings.Contains(string(down), forbidden) {
			t.Errorf("destructive rollback: %s", forbidden)
		}
	}
	// Prior migrations already grant tenants(id,created_at); rollback must retain those.
	if strings.Contains(string(down), "REVOKE SELECT (id, created_at) ON public.tenants") {
		t.Fatal("rollback breaks existing views")
	}
}

func TestAdminV2PostgresPrivileges(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	var role, owner string
	if err := admin.QueryRow(ctx, `SELECT 'platform_admin_read_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),
'platform_admin_view_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&role, &owner); err != nil {
		t.Fatal(err)
	}
	for view, columns := range a2Columns {
		// Migration 74 appends safe settlement facts to the revenue projection;
		// the original 000062 columns keep their order and the contract above.
		if view == "platform_admin_revenue_v1" {
			columns += ", provider, credit_grant_status, settled_at, paid_after_expiry, last_reconciled_at, product_kind, refund_amount_vnd, refund_state"
		}
		readable := columns
		if view == "platform_admin_customers_v1" {
			// Migration 76: the reader has no raw email or phone column.
			readable = strings.NewReplacer(" email,", "", " phone_e164,", "").Replace(columns)
			if _, err := repo.read.Exec(ctx, "SELECT email FROM public."+view+" LIMIT 0"); err == nil {
				t.Fatal("reader can select the raw email column")
			}
			if _, err := repo.read.Exec(ctx, "SELECT phone_e164 FROM public."+view+" LIMIT 0"); err == nil {
				t.Fatal("reader can select the raw phone column")
			}
		}
		rows, err := repo.read.Query(ctx, "SELECT "+readable+" FROM public."+view+" LIMIT 0")
		if err != nil {
			t.Fatalf("reader cannot select %s: %v", view, err)
		}
		fields := rows.FieldDescriptions()
		names := strings.Split(columns, ", ")
		if len(fields) != len(strings.Split(readable, ", ")) {
			t.Fatal("view column count")
		}
		rows.Close()
		var actual []string
		err = admin.QueryRow(ctx, `SELECT array_agg(attname::text ORDER BY attnum) FROM pg_attribute WHERE attrelid=$1::regclass AND attnum>0 AND NOT attisdropped`, "public."+view).Scan(&actual)
		if err != nil || !slices.Equal(actual, names) {
			t.Fatalf("unexpected columns %s: %v (%v)", view, actual, err)
		}
		var barrier bool
		if err = admin.QueryRow(ctx, `SELECT 'security_barrier=true'=ANY(reloptions) FROM pg_class WHERE oid=$1::regclass`, "public."+view).Scan(&barrier); err != nil || !barrier {
			t.Fatal("missing barrier")
		}
		assertA2ViewACL(t, ctx, admin, view, owner, role)
		var selectOnly bool
		if err = admin.QueryRow(ctx, `SELECT NOT has_table_privilege($1,$2,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
AND NOT has_any_column_privilege($1,$2,'INSERT,UPDATE')`, "platform_admin_test_reader", "public."+view).Scan(&selectOnly); err != nil || !selectOnly {
			t.Fatalf("reader write grant on %s: %v", view, err)
		}
	}
	assertOwnerSourceGrants(t, ctx, admin, owner)
	var retainedMembership bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_auth_members WHERE roleid=$1::regrole AND member=current_user::regrole)`, owner).Scan(&retainedMembership); err != nil || retainedMembership {
		t.Fatalf("migrator retains owner membership: %v", err)
	}
	for _, sql := range []string{
		"SELECT * FROM users", "SELECT email FROM users", "SELECT password_hash,google_id FROM users",
		"SELECT * FROM payment_orders", "SELECT checkout_url FROM payment_orders",
		"SELECT provider_order_id,provider_transaction_id,idempotency_key FROM payment_orders",
		"SELECT * FROM customer_contact_profiles", "SELECT phone_e164 FROM customer_contact_profiles",
		"SELECT payload FROM payment_webhook_events", "SELECT * FROM refresh_tokens",
		"SELECT subject_id FROM platform_admin_audit_summary_v1",
		"SELECT checkout_url FROM platform_admin_revenue_v1",
		"SELECT password_hash FROM platform_admin_customers_v1",
		"SELECT content FROM support_messages",
	} {
		if _, err := repo.read.Exec(ctx, sql); err == nil {
			t.Fatalf("reader escaped: %s", sql)
		}
	}
	for _, grant := range []string{"GRANT SELECT (email) ON users TO platform_admin_test_reader", "GRANT SELECT (checkout_url) ON payment_orders TO platform_admin_test_reader", "GRANT SELECT (phone_e164) ON customer_contact_profiles TO platform_admin_test_reader"} {
		execSQL(t, admin, grant)
		err := repo.validateRoles(ctx)
		revoke := strings.ReplaceAll(strings.Replace(grant, "GRANT SELECT", "REVOKE SELECT", 1), " TO ", " FROM ")
		execSQL(t, admin, revoke)
		if err == nil {
			t.Fatal("startup accepted source column grant")
		}
	}
	// Each new view is mandatory at startup.
	for view := range a2Columns {
		revoke, restore := "REVOKE SELECT ON public."+view+" FROM "+role, "GRANT SELECT ON public."+view+" TO "+role
		if view == "platform_admin_customers_v1" {
			revoke = "REVOKE SELECT (" + a2ReaderCustomerColumns + ") ON public." + view + " FROM " + role
			restore = "GRANT SELECT (" + a2ReaderCustomerColumns + ") ON public." + view + " TO " + role
		}
		execSQL(t, admin, revoke)
		err := repo.validateRoles(ctx)
		execSQL(t, admin, restore)
		if err == nil {
			t.Fatalf("startup accepted missing %s grant", view)
		}
		execSQL(t, admin, "ALTER VIEW public."+view+" SET (security_barrier=false)")
		err = repo.validateRoles(ctx)
		execSQL(t, admin, "ALTER VIEW public."+view+" SET (security_barrier=true)")
		if err == nil {
			t.Fatalf("startup accepted missing %s barrier", view)
		}
	}
	// The reader holding a raw contact column is refused at startup (migration 76).
	for _, raw := range []string{"email", "phone_e164"} {
		execSQL(t, admin, "GRANT SELECT ("+raw+") ON public.platform_admin_customers_v1 TO "+role)
		err := repo.validateRoles(ctx)
		execSQL(t, admin, "REVOKE SELECT ("+raw+") ON public.platform_admin_customers_v1 FROM "+role)
		if err == nil {
			t.Fatalf("startup accepted reader grant on raw %s", raw)
		}
	}
	execSQL(t, admin, "GRANT CREATE ON SCHEMA public TO "+owner)
	err := repo.validateRoles(ctx)
	execSQL(t, admin, "REVOKE CREATE ON SCHEMA public FROM "+owner)
	if err == nil {
		t.Fatal("startup accepted owner schema CREATE")
	}
	if err := repo.validateRoles(ctx); err != nil {
		t.Fatalf("restored privileges rejected: %v", err)
	}
}

func TestAdminV2PostgresSemantics(t *testing.T) {
	_, admin := testPGRepo(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var initialUsers, initialWorkspaces int64
	if err := tx.QueryRow(ctx, `SELECT new_users,new_workspaces FROM platform_admin_growth_v1
WHERE bucket_kind='day' AND bucket_at=date_trunc('day',CURRENT_TIMESTAMP AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`).Scan(&initialUsers, &initialWorkspaces); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("A2 fixture: %v", err)
		}
	}
	user, plan := uuid.NewString(), uuid.NewString()
	tenants := []string{uuid.NewString(), uuid.NewString()}
	exec(`INSERT INTO users(id,email,password_hash,full_name,created_at) VALUES ($1,$2,'test',NULL,CURRENT_TIMESTAMP)`, user, user+"@invalid.test")
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,billing_period_months) VALUES ($1,$2,'A2 fixture',0,1)`, plan, "a2_"+plan)
	for i, tenant := range tenants {
		role := "owner"
		if i == 1 {
			role = "member"
		}
		exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES ($1,'A2 workspace',$3,$2)`, tenant, user, "a2-"+tenant)
		exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES ($1,$2,$3)`, tenant, user, role)
		exec(`INSERT INTO customer_subscriptions(tenant_id,plan_id,status,provider) VALUES ($1,$2,'active','momo')`, tenant, plan)
	}
	// Future registrations cannot enter the current or historical growth buckets.
	futureUser, futureTenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'test',CURRENT_TIMESTAMP+interval '1 day')`, futureUser, futureUser+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1,'future',$2,$3,CURRENT_TIMESTAMP+interval '1 day')`, futureTenant, "a2-"+futureTenant, futureUser)
	verifiedAt := time.Date(2026, 1, 3, 1, 2, 3, 0, time.UTC)
	consentAt := verifiedAt.Add(time.Hour)
	exec(`INSERT INTO customer_contact_profiles(user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent,consent_updated_at)
VALUES ($1,'+84901234567',$2,'opted_in','opted_out',$3)`, futureUser, verifiedAt, consentAt)
	// Invalid paid timestamps and non-paid statuses must never inflate revenue.
	for i, status := range []string{"paid", "paid", "paid", "paid", "pending", "failed", "cancelled", "expired"} {
		paidAt := "2026-01-02T00:00:00Z"
		var timestamp any = paidAt
		if i == 2 {
			timestamp = nil
		} else if i == 3 {
			timestamp = "infinity"
		}
		exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at)
VALUES ($1,$2,$3,'momo',$4,$4,$5,$6,CURRENT_TIMESTAMP,'2026-01-01',$7::text::timestamptz)`, tenants[i%2], user, plan, uuid.NewString(), int64((i+1)*1000), status, timestamp)
	}
	// Read the uncommitted fixtures as the restricted runtime login, with no
	// tenant context. Rollback keeps existing shared fixtures untouched.
	for _, table := range []string{"tenant_members", "customer_subscriptions", "payment_orders"} {
		exec("ALTER TABLE public." + table + " FORCE ROW LEVEL SECURITY")
	}
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	exec(`SELECT set_config('app.current_tenant','',true)`)
	var memberships, subscriptions, orders int
	var email, consent string
	var name, phone *string
	var lastPaid time.Time
	if err := tx.QueryRow(ctx, `SELECT email_masked,full_name,phone_masked,survey_email_consent,jsonb_array_length(current_subscriptions),last_paid_at
FROM platform_admin_customers_v1 WHERE user_id=$1`, user).Scan(&email, &name, &phone, &consent, &subscriptions, &lastPaid); err != nil {
		t.Fatal(err)
	}
	if email != *maskEmail(user + "@invalid.test") || name != nil || phone != nil || consent != "unknown" || subscriptions != 2 || !lastPaid.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("canonical customer identity, absent contact, memberships or last-paid semantics differ")
	}
	var contactUser, contactPhone, emailConsent, phoneConsent string
	var projectedVerifiedAt, projectedConsentAt time.Time
	if err := tx.QueryRow(ctx, `SELECT user_id::text,phone_masked,phone_verified_at,survey_email_consent,survey_phone_consent,consent_updated_at
FROM platform_admin_customers_v1 WHERE user_id=$1`, futureUser).Scan(&contactUser, &contactPhone, &projectedVerifiedAt, &emailConsent, &phoneConsent, &projectedConsentAt); err != nil {
		t.Fatal(err)
	}
	if contactUser != futureUser || contactPhone != *maskPhone("+84901234567") || !projectedVerifiedAt.Equal(verifiedAt) || emailConsent != "opted_in" || phoneConsent != "opted_out" || !projectedConsentAt.Equal(consentAt) {
		t.Fatal("positive contact fixture lost canonical phone, verification or consent fields")
	}
	var roles []string
	expectedRoles := []string{"owner", "member"}
	if tenants[0] > tenants[1] {
		slices.Reverse(expectedRoles)
	}
	if err := tx.QueryRow(ctx, `SELECT array_agg(item->>'role' ORDER BY ordinality) FROM platform_admin_customers_v1,
jsonb_array_elements(current_subscriptions) WITH ORDINALITY AS subscription(item,ordinality) WHERE user_id=$1`, user).Scan(&roles); err != nil || !slices.Equal(roles, expectedRoles) {
		t.Fatalf("subscription membership roles: %v (%v)", roles, err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM platform_admin_customer_memberships_v1 WHERE user_id=$1`, user).Scan(&memberships); err != nil || memberships != 2 {
		t.Fatalf("cross-workspace memberships: %d (%v)", memberships, err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM platform_admin_revenue_v1 WHERE user_id=$1`, user).Scan(&orders); err != nil || orders != 8 {
		t.Fatalf("transaction facts: %d (%v)", orders, err)
	}
	for view, filter := range map[string]string{
		"platform_admin_revenue_by_plan_v1":     "plan_id=$1",
		"platform_admin_revenue_by_merchant_v1": "merchant_id=ANY($1::uuid[])",
	} {
		var argument any = plan
		if strings.Contains(filter, "merchant_id") {
			argument = tenants
		}
		var count, amount int64
		if err := tx.QueryRow(ctx, fmt.Sprintf("SELECT sum(paid_order_count)::bigint,sum(revenue_vnd)::bigint FROM %s WHERE %s", view, filter), argument).Scan(&count, &amount); err != nil || count != 2 || amount != 3000 {
			t.Fatalf("%s paid revenue: count=%d amount=%d (%v)", view, count, amount, err)
		}
	}
	var days, months, future int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE bucket_kind='day'),count(*) FILTER (WHERE bucket_kind='month'),
count(*) FILTER (WHERE bucket_at>CURRENT_TIMESTAMP) FROM platform_admin_growth_v1`).Scan(&days, &months, &future); err != nil || days != 366 || months != 120 || future != 0 {
		t.Fatalf("growth bounds: days=%d months=%d future=%d (%v)", days, months, future, err)
	}
	var users, workspaces int64
	if err := tx.QueryRow(ctx, `SELECT new_users,new_workspaces FROM platform_admin_growth_v1
WHERE bucket_kind='day' AND bucket_at=date_trunc('day',CURRENT_TIMESTAMP AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`).Scan(&users, &workspaces); err != nil || users != initialUsers+1 || workspaces != initialWorkspaces+2 {
		t.Fatalf("growth counts include future or omit current registrations: users=%d workspaces=%d (%v)", users, workspaces, err)
	}
}

type a2RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func assertA2ViewACL(t *testing.T, ctx context.Context, db a2RowQuerier, view, owner, reader string) {
	t.Helper()
	var grantees []string
	err := db.QueryRow(ctx, `SELECT array_agg(DISTINCT acl.grantee::regrole::text ORDER BY acl.grantee::regrole::text)
FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl WHERE c.oid=$1::regclass`, "public."+view).Scan(&grantees)
	expected := []string{owner, reader}
	var isolated bool
	if e := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid='public.platform_admin_customers_v1'::regclass AND attname='email_masked' AND NOT attisdropped)`).Scan(&isolated); e != nil {
		t.Fatal(e)
	}
	if isolated && view == "platform_admin_customers_v1" {
		expected = []string{owner} // migration 76: the reader holds column grants only
	}
	slices.Sort(expected)
	if err != nil || !slices.Equal(grantees, expected) {
		t.Fatalf("%s ACL grantees: %v (%v)", view, grantees, err)
	}
	var onlySelect bool
	err = db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
WHERE c.oid=$1::regclass AND acl.grantee=$2::regrole AND (acl.privilege_type<>'SELECT' OR acl.is_grantable))`, "public."+view, reader).Scan(&onlySelect)
	if err != nil || !onlySelect {
		t.Fatalf("%s reader must have SELECT without grant option: %v", view, err)
	}
}

func TestAdminV2PostgresRoundTrip(t *testing.T) {
	repo, admin := testPGRepo(t) // validates all thirteen views after migrations
	ctx := context.Background()
	// Feedback/survey (58/61) and Task3 (64) projections depend on A2 sources.
	// Unwind them first, then replay in migration order.
	var up, down []string
	unwound := map[string]bool{}
	for _, name := range a2RoundTripDown {
		down = append(down, a2MigrationSQL(t, name))
	}
	for _, name := range a2RoundTripUp {
		sql := a2MigrationSQL(t, name)
		up = append(up, sql)
		for _, view := range migrationViews(sql) {
			unwound[view] = true
		}
	}
	upSQL, downSQL := strings.Join(up, "\n"), strings.Join(down, "\n")
	apply := func(sql string) error {
		tx, err := admin.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := apply(downSQL); err != nil {
		t.Fatalf("A2 down: %v", err)
	}
	restored := false
	defer func() {
		if !restored {
			if err := apply(upSQL); err != nil {
				t.Errorf("restore A2 after failed round-trip: %v", err)
			}
		}
	}()
	for _, view := range safeViews {
		if unwound[view] {
			// Dependent projections are absent, never left reading revoked sources.
			var present bool
			if err := admin.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+view).Scan(&present); err != nil || present {
				t.Fatalf("A2 down left dependent view %s in place: %v", view, err)
			}
			continue
		}
		if _, err := repo.read.Exec(ctx, "SELECT 1 FROM public."+view+" LIMIT 1"); err != nil {
			t.Fatalf("A2 down broke pre-A2 view %s: %v", view, err)
		}
	}
	if err := apply(upSQL); err != nil {
		t.Fatalf("A2 reapply: %v", err)
	}
	restored = true
	if err := repo.validateRoles(ctx); err != nil {
		t.Fatalf("startup validation after A2 down/up: %v", err)
	}
	// Re-up leaves every projection, including Task3's, usable by the
	// restricted reader with exact least-privilege owner source grants.
	var owner, reader string
	if err := admin.QueryRow(ctx, `SELECT 'platform_admin_view_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),
'platform_admin_read_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&owner, &reader); err != nil {
		t.Fatal(err)
	}
	for _, view := range safeViews {
		columns := "*"
		switch view {
		case "platform_admin_customers_v1":
			columns = a2ReaderCustomerColumns // the reader has no raw contact column
		case "platform_admin_feedback_v1", "platform_admin_survey_eligible_v1":
			columns = "user_id, email_masked, phone_masked"
		}
		if _, err := repo.read.Exec(ctx, "SELECT "+columns+" FROM public."+view+" LIMIT 1"); err != nil {
			t.Fatalf("A2 down/up left view %s unusable: %v", view, err)
		}
	}
	for _, view := range []string{"platform_admin_business_profiles_v1", "platform_admin_workspace_context_v1", "platform_admin_customer_support_context_v1"} {
		if !unwound[view] {
			t.Fatalf("Task3 view %s not covered by the A2 round trip", view)
		}
		assertA2ViewACL(t, ctx, admin, view, owner, reader)
	}
	assertOwnerSourceGrants(t, ctx, admin, owner)
}

func TestAdminV2PostgresNonSuperuserRollbackAndDefaultACL(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("non-superuser migration fixture: %v", err)
		}
	}
	// Remove only dependent projections inside this rolled-back fixture,
	// before assigning the A2 table ownership to the restricted migrator.
	exec(a2MigrationSQL(t, "000066_platform_admin_feedback_views.down.sql"))
	var owner, reader string
	if err := tx.QueryRow(ctx, `SELECT 'platform_admin_view_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),
'platform_admin_read_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&owner, &reader); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	migrator, manager, third := "a2_migrate_"+suffix, "a2_manager_"+suffix, "a2_other_"+suffix
	for _, role := range []string{migrator, manager, third} {
		exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS")
	}
	// An administrative broker permits temporary grants but gives the migrator
	// neither inherited owner privileges nor an existing SET path to the owner.
	exec("GRANT " + owner + " TO " + manager + " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE")
	exec("GRANT " + manager + " TO " + migrator + " WITH INHERIT TRUE, SET TRUE")
	exec("GRANT USAGE, CREATE ON SCHEMA public TO " + migrator + " WITH GRANT OPTION")
	for table := range a2Grants {
		exec("ALTER TABLE public." + table + " OWNER TO " + migrator)
	}
	exec("ALTER DEFAULT PRIVILEGES FOR ROLE " + migrator + " IN SCHEMA public GRANT SELECT ON TABLES TO " + third)
	exec("ALTER DEFAULT PRIVILEGES FOR ROLE " + migrator + " IN SCHEMA public GRANT ALL ON TABLES TO " + reader)
	// SESSION AUTHORIZATION, rather than SET ROLE, prevents an up-migration
	// RESET ROLE from accidentally returning to the superuser fixture session.
	exec("SET LOCAL SESSION AUTHORIZATION " + migrator)
	assertRestrictedMigrator := func() {
		t.Helper()
		var restricted bool
		if err := tx.QueryRow(ctx, `SELECT current_user=$1 AND session_user=$1 AND NOT rolsuper
AND NOT pg_has_role(current_user,$2,'USAGE') AND NOT pg_has_role(current_user,$2,'SET')
AND NOT EXISTS(SELECT 1 FROM pg_auth_members WHERE roleid=$2::regrole AND member=current_user::regrole)
FROM pg_roles WHERE rolname=current_user`, migrator, owner).Scan(&restricted); err != nil || !restricted {
			t.Fatalf("migrator must have no superuser/owner privileges or retained membership: %v", err)
		}
	}
	assertRestrictedMigrator()
	exec(a2MigrationSQL(t, "000062_platform_admin_customer_business_views.down.sql"))
	assertRestrictedMigrator()
	exec(a2MigrationSQL(t, "000062_platform_admin_customer_business_views.up.sql"))
	assertRestrictedMigrator()
	for view := range a2Columns {
		assertA2ViewACL(t, ctx, tx, view, owner, reader)
		var leaked bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1,$2,'SELECT')`, third, "public."+view).Scan(&leaked); err != nil || leaked {
			t.Fatalf("default ACL leaked %s to third role: %v", view, err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.validateRoles(ctx); err != nil {
		t.Fatalf("fixture rollback failed to restore platform-admin roles: %v", err)
	}
}

// Migration 000111 as a restricted (non-superuser, no CREATEROLE) schema owner, the same role shape as the 000062 proof above: the
// view owner is held only temporarily through the administrative broker and the views are created by it.
func TestUnitReportViewsMigrateUnderANonSuperuserOwner(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("non-superuser migration fixture: %v", err)
		}
	}
	var owner, reader string
	if err := tx.QueryRow(ctx, `SELECT 'platform_admin_view_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),
'platform_admin_read_'||left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&owner, &reader); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	migrator, manager := "u111_migrate_"+suffix, "u111_manager_"+suffix
	for _, role := range []string{migrator, manager} {
		exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS")
	}
	exec("GRANT " + owner + " TO " + manager + " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE")
	exec("GRANT " + manager + " TO " + migrator + " WITH INHERIT TRUE, SET TRUE")
	exec("GRANT USAGE, CREATE ON SCHEMA public TO " + migrator + " WITH GRANT OPTION")
	for _, table := range []string{"payment_orders", "unit_wallet_ledger"} {
		exec("ALTER TABLE public." + table + " OWNER TO " + migrator)
	}
	exec(a2MigrationSQL(t, "000111_unit_report_views.down.sql"))
	exec("SET LOCAL SESSION AUTHORIZATION " + migrator)
	var restricted bool
	if err := tx.QueryRow(ctx, `SELECT NOT rolsuper AND NOT pg_has_role(current_user,$1,'USAGE') AND NOT pg_has_role(current_user,$1,'SET') FROM pg_roles WHERE rolname=current_user`, owner).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("the migrator must hold no owner privileges before the migration: %v", err)
	}
	exec(a2MigrationSQL(t, "000111_unit_report_views.up.sql"))
	if err := tx.QueryRow(ctx, `SELECT NOT pg_has_role(current_user,$1,'USAGE') AND NOT pg_has_role(current_user,$1,'SET')
AND NOT has_schema_privilege($1,'public','CREATE') FROM pg_roles WHERE rolname=current_user`, owner).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("the temporary membership and schema CREATE must be revoked afterwards: %v", err)
	}
	for _, view := range []string{"platform_admin_unit_sales_v1", "platform_admin_unit_usage_v1"} {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT c.relowner::regrole::text=$2 AND has_table_privilege($3,c.oid,'SELECT') AND NOT has_table_privilege('public',c.oid,'SELECT')
FROM pg_class c WHERE c.oid=('public.'||$1)::regclass`, view, owner, reader).Scan(&ok); err != nil || !ok {
			t.Fatalf("%s must be owned by the view owner, readable by the reader and not public: %v", view, err)
		}
	}
	exec(a2MigrationSQL(t, "000111_unit_report_views.down.sql"))
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.validateRoles(ctx); err != nil {
		t.Fatalf("fixture rollback failed to restore platform-admin roles: %v", err)
	}
}
