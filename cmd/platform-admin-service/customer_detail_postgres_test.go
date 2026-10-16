package main

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestTask3CustomerDetailPostgresPopulationPrivacyAndFilters(t *testing.T) {
	repo, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, tenant1, tenant2 := uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Now().UTC()
	signup := now.Add(-time.Hour)
	exec(`INSERT INTO users(id,email,password_hash,full_name,created_at) VALUES($1,$2,'TASK3_PRIVATE_HASH','Enterprise Business Shop',$3)`, user, revealEmail, signup)
	exec(`INSERT INTO customer_contact_profiles(user_id,phone_e164) VALUES($1,$2)`, user, revealPhone)
	for _, tenant := range []string{tenant1, tenant2} {
		exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'Task3 workspace',$1::text,$2::uuid)`, tenant, user)
		exec(`INSERT INTO tenant_members(tenant_id,user_id,role,joined_at) VALUES($1,$2,'owner',$3)`, tenant, user, signup)
	}
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: now.Add(-24 * time.Hour), To: now, Limit: 25, Bucket: "day", Search: "Enterprise Business Shop"}
	out, err := adminUsers(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.Items) != 1 || len(out.Items[0].Workspaces) != 2 {
		t.Fatalf("person vs memberships double counted: %+v", out)
	}
	for _, workspace := range out.Items[0].Workspaces {
		if workspace.BusinessProfile.AccountKind != "unknown" || workspace.BusinessProfile.OperatingScale != "unknown" || workspace.BusinessProfile.Provenance != "unknown" {
			t.Fatal("classification inferred from name or memberships")
		}
	}
	exec(`RESET ROLE`)
	exec(`INSERT INTO customer_business_profiles(tenant_id,account_kind,organization_kind,operating_scale,provenance) VALUES($1,'organization','retail_shop','small','self_declared')`, tenant1)
	exec(`INSERT INTO customer_business_profiles(tenant_id,account_kind,organization_kind,operating_scale,provenance) VALUES($1,'organization','business','enterprise','operator_verified')`, tenant2)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	for _, tc := range []struct {
		org, scale string
		want       int64
	}{{"retail_shop", "small", 1}, {"business", "enterprise", 1}, {"retail_shop", "enterprise", 0}, {"unknown", "unknown", 0}} {
		q.OrganizationKind, q.OperatingScale = tc.org, tc.scale
		out, err = adminUsers(ctx, tx, q)
		if err != nil || out.Total != tc.want {
			t.Fatalf("same-workspace filter %+v got %d %v", tc, out.Total, err)
		}
	}
	q = businessQuery{From: now.Add(-24 * time.Hour), To: now, Limit: 1, Bucket: "day", CustomerID: user}
	detail, err := adminCustomerDetail(ctx, tx, q)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Population != "registered_person" || len(detail.Customer.Workspaces) != 2 || len(detail.Livestreams) != 2 || detail.Usage.Availability != "unknown" || detail.Support.Cases.Availability != "unknown" || detail.Payments.Availability != "available" || detail.Payments.Transactions != 0 || detail.Payments.PaidRevenue.Value == nil || *detail.Payments.PaidRevenue.Value != 0 {
		t.Fatalf("detail availability/population contract: %+v", detail)
	}
	raw, err := privateDirectoryJSON(detail)
	if err != nil {
		t.Fatal(err)
	}
	assertNoRawContact(t, string(raw))
	if strings.Contains(string(raw), "TASK3_PRIVATE_HASH") {
		t.Fatal("credential exposed")
	}
	var wire map[string]any
	if json.Unmarshal(raw, &wire) != nil {
		t.Fatal("detail JSON invalid")
	}
	_ = repo // validate restricted reader/auditor roles before source transaction proof
}

func TestTask3MigrationPostgresACLChecksRollbackAndReplay(t *testing.T) {
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// A creator default grant and an existing column grant must both be removed.
	probe := "task3_probe_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	exec("CREATE ROLE " + pgIdent(probe) + " NOLOGIN")
	exec("ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO " + pgIdent(probe))
	exec("GRANT SELECT(account_kind) ON customer_business_profiles TO " + pgIdent(probe))
	exec("GRANT SELECT(request_hash) ON customer_management_commands TO PUBLIC")
	exec(a2MigrationSQL(t, "000064_customer_business_profiles.up.sql"))
	for _, table := range []string{"customer_business_profiles", "customer_management_commands"} {
		var unsafe bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1,$2,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege($1,$2,'SELECT,INSERT,UPDATE,REFERENCES')`, probe, table).Scan(&unsafe); err != nil || unsafe {
			t.Fatalf("default ACL escaped %s: %v %v", table, unsafe, err)
		}
	}
	user, tenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'FIXTURE')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1::uuid,'Task3 migration',$1::text,$2)`, tenant, user)
	exec(`INSERT INTO customer_business_profiles(tenant_id) VALUES($1)`, tenant)
	invalid := []string{`account_kind='company'`, `organization_kind='legal_company'`, `operating_scale='huge'`, `provenance='guessed'`, `account_kind='individual',organization_kind='business',provenance='self_declared'`, `account_kind='organization',provenance='unknown'`, `version=0`}
	for _, assignment := range invalid {
		exec("SAVEPOINT task3_constraint")
		_, err := tx.Exec(ctx, `UPDATE customer_business_profiles SET `+assignment+` WHERE tenant_id=$1`, tenant)
		if err == nil {
			t.Fatalf("schema accepted %s", assignment)
		}
		exec("ROLLBACK TO SAVEPOINT task3_constraint")
	}
	commandID := uuid.NewString()
	exec(`INSERT INTO customer_management_commands(id,operator_subject_id,session_jti,idempotency_key,target_id,command,purpose,request_hash,result) VALUES($1,$2,$3,$4,$5,'account_state','account_security',decode(repeat('00',32),'hex'),'{"active":false,"updated_at":"2026-10-16T00:00:00Z"}'::jsonb)`, commandID, uuid.NewString(), uuid.NewString(), uuid.NewString(), user)
	exec(a2MigrationSQL(t, "000064_customer_business_profiles.down.sql"))
	var ownerRole string
	if err := tx.QueryRow(ctx, `SELECT 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&ownerRole); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		table, column string
		want          bool
	}{
		{"stream_sessions", "actual_start_at", false}, {"users", "updated_at", false},
		{"customer_inquiries", "user_id", false}, {"support_conversations", "user_id", false},
		{"customer_business_profiles", "account_kind", false},
		{"stream_sessions", "tenant_id", true}, {"customer_feedback", "user_id", true},
	} {
		var granted bool
		if err := tx.QueryRow(ctx, `SELECT has_column_privilege($1,$2,$3,'SELECT')`, ownerRole, tc.table, tc.column).Scan(&granted); err != nil || granted != tc.want {
			t.Fatalf("down ACL %s.%s granted=%v want=%v err=%v", tc.table, tc.column, granted, tc.want, err)
		}
	}
	var policies int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_policy WHERE polname='platform_admin_customer_context_select' AND polrelid IN ('stream_sessions'::regclass,'customer_feedback'::regclass)`).Scan(&policies); err != nil || policies != 0 {
		t.Fatal("migration64 policies survive rollback")
	}
	for _, view := range []string{"platform_admin_customers_v1", "platform_admin_feedback_v1", "platform_admin_merchants_v1"} {
		exec("SET LOCAL ROLE " + pgIdent(ownerRole))
		exec("SELECT * FROM public." + view + " LIMIT 0")
		exec("RESET ROLE")
	}
	var retained int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM customer_business_profiles WHERE tenant_id=$1`, tenant).Scan(&retained); err != nil || retained != 1 {
		t.Fatal("rollback erased profile")
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM customer_management_commands WHERE id=$1`, commandID).Scan(&retained); err != nil || retained != 1 {
		t.Fatal("rollback erased immutable command evidence")
	}
	exec("SAVEPOINT task3_immutable_after_down")
	if _, err := tx.Exec(ctx, `DELETE FROM customer_management_commands WHERE id=$1`, commandID); err == nil {
		t.Fatal("rollback removed immutable command protection")
	}
	exec("ROLLBACK TO SAVEPOINT task3_immutable_after_down")
	exec(a2MigrationSQL(t, "000064_customer_business_profiles.up.sql"))
	for _, tc := range []struct{ table, column string }{{"stream_sessions", "actual_start_at"}, {"users", "updated_at"}, {"customer_inquiries", "user_id"}, {"support_conversations", "user_id"}, {"customer_business_profiles", "account_kind"}} {
		var granted bool
		if err := tx.QueryRow(ctx, `SELECT has_column_privilege($1,$2,$3,'SELECT')`, ownerRole, tc.table, tc.column).Scan(&granted); err != nil || !granted {
			t.Fatalf("up did not restore required ACL %s.%s", tc.table, tc.column)
		}
	}
	for _, view := range []string{"platform_admin_business_profiles_v1", "platform_admin_workspace_context_v1", "platform_admin_customer_support_context_v1"} {
		var safe bool
		if err := tx.QueryRow(ctx, `SELECT 'security_barrier=true'=ANY(reloptions) FROM pg_class WHERE oid=to_regclass($1)`, view).Scan(&safe); err != nil || !safe {
			t.Fatalf("unsafe replay projection %s", view)
		}
	}
	// Owner-specific commands are not executable SECURITY DEFINER escape hatches.
	var functions int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_proc WHERE proname LIKE 'customer_management%' AND prosecdef`).Scan(&functions); err != nil || functions != 0 {
		t.Fatal("unexpected mutation escape hatch")
	}
}
