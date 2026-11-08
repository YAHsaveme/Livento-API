package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Exact source columns migration 72 adds to the shared view owner. Kept apart
// from a2Grants so neither least-privilege contract absorbs later grants;
// users.updated_at is the auth-owned account-state concurrency token.
var task3SourceGrants = map[string][]string{
	"customer_business_profiles": {"account_kind", "operating_scale", "organization_kind", "provenance", "tenant_id", "updated_at", "version"},
	"customer_feedback":          {"user_id"}, // re-asserted 65 grant; 71 down keeps it
	"customer_inquiries":         {"user_id"},
	"stream_sessions":            {"actual_start_at"},
	"support_conversations":      {"user_id"},
	"users":                      {"updated_at"},
}

// Exact source columns migration 75 adds to the shared view owner (payment
// settlement facts for the revenue projection). Kept apart from task3SourceGrants
// because that set is pinned to migration 72. email_outbox (status, created_at)
// is not an a2Grants table; its exact grant is asserted by
// TestLatestOperationsPostgres and the 74 migration contract tests.
var latestOperationsSourceGrants = map[string][]string{
	"payment_orders": {"credit_grant_status", "last_reconciled_at", "paid_after_expiry", "product_kind", "provider", "settled_at"},
}

// Exact extra source columns migration 111 gives the view owner: the units a paid order granted (platform_admin_unit_sales_v1).
var unitReportSourceGrants = map[string][]string{
	"payment_orders": {"photo_units_granted", "video_units_granted"},
}

// Exact extra source columns migration 104 gives the view owner: whole audit rows (platform_admin_audit_rows_v1).
var group3bSourceGrants = map[string][]string{
	"platform_admin_audit": {"id", "page_limit", "page_offset", "subject_id", "window_from", "window_to"},
}

// Exact extra source column migration 81 gives the shared view owner (live end time for the session cost view).
// session_cost_events itself is not an a2Grants table; its grant is asserted by TestSessionCostsPostgres.
var sessionCostSourceGrants = map[string][]string{
	"stream_sessions": {"actual_end_at"},
}

// Owner grants migration 72 restates verbatim from earlier migrations; they
// must already be granted by 51-70 and add no exposure. The 71 down keeps
// them, since migration 51 still owns stream_sessions.tenant_id.
var task3RestatedGrants = map[string][]string{
	"stream_sessions": {"tenant_id"},
}

// A2's historical down/up runs as an ordered migrator would: every later
// migration whose projections read A2-revoked sources is unwound first and
// replayed after, so its views are absent, never broken, in between.
var a2RoundTripDown = []string{
	"000111_unit_report_views.down.sql",
	"000105_admin_refunds_and_views.down.sql",
	"000081_session_cost_events.down.sql",
	"000076_platform_admin_contact_isolation.down.sql",
	"000075_platform_admin_latest_operations.down.sql",
	"000074_customer_support_cases.down.sql",
	"000073_platform_admin_business_executions.down.sql",
	"000072_customer_business_profiles.down.sql",
	"000066_platform_admin_feedback_views.down.sql",
	"000062_platform_admin_customer_business_views.down.sql",
}
var a2RoundTripUp = []string{
	"000062_platform_admin_customer_business_views.up.sql",
	"000066_platform_admin_feedback_views.up.sql",
	"000069_platform_admin_survey_channel_privacy.up.sql",
	"000072_customer_business_profiles.up.sql",
	"000073_platform_admin_business_executions.up.sql",
	"000074_customer_support_cases.up.sql",
	"000075_platform_admin_latest_operations.up.sql",
	"000076_platform_admin_contact_isolation.up.sql",
	"000081_session_cost_events.up.sql",
	"000105_admin_refunds_and_views.up.sql",
	"000111_unit_report_views.up.sql",
}

var (
	createdViewRE = regexp.MustCompile(`CREATE (?:OR REPLACE )?VIEW public\.([a-z0-9_]+)`)
	droppedViewRE = regexp.MustCompile(`DROP VIEW IF EXISTS ([^;]+);`)
	readSourceRE  = regexp.MustCompile(`(?:FROM|JOIN) public\.([a-z0-9_]+)`)
	revokedRE     = regexp.MustCompile(`REVOKE SELECT \(([^)]+)\) ON ((?:public\.[a-z0-9_]+(?:,\s*)?)+) FROM %I`)
	grantedRE     = regexp.MustCompile(`GRANT SELECT \(([^)]+)\) ON ((?:public\.[a-z0-9_]+(?:,\s*)?)+) TO %I',\s*owner_role`)
)

func migrationViews(sql string) []string {
	var out []string
	for _, m := range createdViewRE.FindAllStringSubmatch(sql, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

func droppedViews(sql string) map[string]bool {
	out := map[string]bool{}
	for _, m := range droppedViewRE.FindAllStringSubmatch(sql, -1) {
		for _, view := range strings.Split(m[1], ",") {
			out[strings.TrimPrefix(strings.TrimSpace(view), "public.")] = true
		}
	}
	return out
}

func columnACL(re *regexp.Regexp, sql string) map[string][]string {
	out := map[string][]string{}
	for _, m := range re.FindAllStringSubmatch(sql, -1) {
		for _, table := range strings.Split(m[2], ",") {
			table = strings.TrimPrefix(strings.TrimSpace(table), "public.")
			for _, column := range strings.Split(m[1], ",") {
				out[table] = append(out[table], strings.TrimSpace(column))
			}
		}
	}
	for table := range out {
		slices.Sort(out[table])
		out[table] = slices.Compact(out[table])
	}
	return out
}

// Owner column grants accumulated by up migrations 51-70, net of revokes.
func preTask3OwnerGrants(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	out := map[string][]string{}
	scanned := 0
	for _, file := range files {
		name := filepath.Base(file)
		n, err := strconv.Atoi(name[:6])
		if err != nil {
			t.Fatal(err)
		}
		if n < 51 || n >= 72 {
			continue
		}
		scanned++
		sql := a2MigrationSQL(t, name)
		for table, columns := range columnACL(grantedRE, sql) {
			out[table] = append(out[table], columns...)
		}
		for table, columns := range columnACL(revokedRE, sql) {
			out[table] = slices.DeleteFunc(out[table], func(c string) bool { return slices.Contains(columns, c) })
		}
	}
	// 20 admin-chain migrations in 51-71 plus main's own 000060 (top-up packs), which sits inside the range and grants nothing.
	if scanned != 21 {
		t.Fatalf("scanned %d migrations in 51-71, want 21", scanned)
	}
	for table := range out {
		slices.Sort(out[table])
		out[table] = slices.Compact(out[table])
	}
	return out
}

func TestTask3SourceGrantsMatchMigration(t *testing.T) {
	granted := columnACL(grantedRE, a2MigrationSQL(t, "000072_customer_business_profiles.up.sql"))
	prior := preTask3OwnerGrants(t)
	if !slices.Contains(prior["stream_sessions"], "tenant_id") || !slices.Contains(prior["customer_feedback"], "user_id") {
		t.Fatalf("pre-71 grant parser drifted: %v", prior)
	}
	tables := map[string]bool{}
	for table := range task3SourceGrants {
		tables[table] = true
	}
	for table, columns := range task3RestatedGrants {
		tables[table] = true
		for _, column := range columns {
			if !slices.Contains(prior[table], column) {
				t.Errorf("restated %s.%s is not granted by migrations 51-70", table, column)
			}
			if slices.Contains(task3SourceGrants[table], column) {
				t.Errorf("%s.%s is both reviewed and restated", table, column)
			}
		}
	}
	if len(granted) != len(tables) {
		t.Errorf("migration 72 owner grants %v differ from the reviewed exact set", granted)
	}
	for table := range tables {
		want := slices.Concat(task3SourceGrants[table], task3RestatedGrants[table])
		slices.Sort(want)
		if !slices.Equal(granted[table], want) {
			t.Errorf("migration 72 grants %s(%v), reviewed exact set is %v", table, granted[table], want)
		}
		// The new privilege delta must be exactly the reviewed Task3 additions.
		var delta, wantDelta []string
		for _, column := range granted[table] {
			if !slices.Contains(prior[table], column) {
				delta = append(delta, column)
			}
		}
		for _, column := range task3SourceGrants[table] {
			if !slices.Contains(prior[table], column) {
				wantDelta = append(wantDelta, column)
			}
		}
		if !slices.Equal(delta, wantDelta) {
			t.Errorf("migration 72 adds %s(%v), reviewed new delta is %v", table, delta, wantDelta)
		}
	}
	if !slices.Equal(granted["stream_sessions"], []string{"actual_start_at", "tenant_id"}) {
		t.Errorf("stream_sessions grant line drifted: %v", granted["stream_sessions"])
	}
	for _, column := range granted["users"] {
		if column != "updated_at" && !strings.Contains(a2Grants["users"], column) {
			t.Errorf("migration 72 expands users exposure: %s", column)
		}
	}
	for _, forbidden := range []string{"password_hash", "google_id", "phone_e164", "email", "full_name"} {
		for table, columns := range granted {
			if slices.Contains(columns, forbidden) {
				t.Errorf("migration 72 grants credential/PII column %s.%s", table, forbidden)
			}
		}
	}
}

func TestA2RoundTripUnwindsDependentMigrations(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	a2Down := a2MigrationSQL(t, "000062_platform_admin_customer_business_views.down.sql")
	affected := droppedViews(a2Down)
	for table := range columnACL(revokedRE, a2Down) {
		affected[table] = true
	}
	downIndex := slices.Index(a2RoundTripDown, "000062_platform_admin_customer_business_views.down.sql")
	if downIndex != len(a2RoundTripDown)-1 || a2RoundTripUp[0] != "000062_platform_admin_customer_business_views.up.sql" {
		t.Fatal("A2 itself must be the last down and the first up")
	}
	if !slices.IsSorted(a2RoundTripUp) || !slices.IsSortedFunc(a2RoundTripDown, func(a, b string) int { return strings.Compare(b, a) }) {
		t.Fatal("round trip must unwind in reverse and replay in migration order")
	}
	dropped := map[string]bool{}
	for _, name := range a2RoundTripDown[:downIndex] {
		for view := range droppedViews(a2MigrationSQL(t, name)) {
			dropped[view] = true
		}
	}
	dependents := 0
	for _, file := range files {
		name := filepath.Base(file)
		n, err := strconv.Atoi(name[:6])
		if err != nil {
			t.Fatal(err)
		}
		if n <= 62 {
			continue
		}
		sql := a2MigrationSQL(t, name)
		views := migrationViews(sql)
		dependent := false
		for _, m := range readSourceRE.FindAllStringSubmatch(sql, -1) {
			dependent = dependent || affected[m[1]]
		}
		if len(views) == 0 || !dependent {
			continue
		}
		dependents++
		if !slices.Contains(a2RoundTripUp, name) {
			t.Errorf("A2 round trip never replays dependent %s", name)
		}
		for _, view := range views {
			// A view this migration only re-defines in place (CREATE OR REPLACE, appended columns) belongs to
			// A2, whose own down drops it; the migration's down restores access and leaves the view to A2.
			if droppedViews(a2Down)[view] && strings.Contains(sql, "CREATE OR REPLACE VIEW public."+view) && !strings.Contains(sql, "CREATE VIEW public."+view) {
				continue
			}
			if !dropped[view] {
				t.Errorf("A2 down would leave %s view %s reading revoked sources; unwind it first", name, view)
			}
			affected[view] = true
		}
		down := strings.Replace(name, ".up.sql", ".down.sql", 1)
		if slices.Contains(a2RoundTripDown, down) {
			for table := range columnACL(revokedRE, a2MigrationSQL(t, down)) {
				affected[table] = true
			}
		}
	}
	if dependents < 3 {
		t.Fatalf("dependency scan found only %d later projections; parser drifted", dependents)
	}
}

// Every A2 source table's owner SELECT columns equal exactly the reviewed
// migration grants that touch it: A2, migration 52 (tenants) and migration 72.
func assertOwnerSourceGrants(t *testing.T, ctx context.Context, db a2RowQuerier, owner string) {
	t.Helper()
	for table, columns := range a2Grants {
		allowed := strings.Split(columns, ", ")
		if table == "tenants" {
			allowed = append(allowed, "id", "created_at") // migration 52
		}
		allowed = append(allowed, task3SourceGrants[table]...)
		allowed = append(allowed, latestOperationsSourceGrants[table]...)
		allowed = append(allowed, sessionCostSourceGrants[table]...)
		allowed = append(allowed, group3bSourceGrants[table]...)
		allowed = append(allowed, unitReportSourceGrants[table]...)
		var actual []string
		if err := db.QueryRow(ctx, `SELECT array_agg(attname::text ORDER BY attname) FROM pg_attribute
WHERE attrelid=$2::regclass AND attnum>0 AND NOT attisdropped AND has_column_privilege($1,attrelid,attname,'SELECT')`, owner, "public."+table).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		slices.Sort(allowed)
		if !slices.Equal(actual, allowed) {
			t.Fatalf("owner source grant differs on %s: %v", table, actual)
		}
	}
}

// Stale plan fixtures must satisfy migration 24's display-price invariant
// rather than relying on the zero default.
func TestPostgresPlanFixturesSatisfyCanonicalPriceCheck(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	insert := regexp.MustCompile(`INSERT INTO service_plans\(([^)]*)\) VALUES \(([^` + "`" + `]*)\)`)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range insert.FindAllStringSubmatch(string(raw), -1) {
			columns := strings.Split(m[1], ",")
			if slices.Contains(columns, "original_amount_vnd") {
				continue
			}
			i := slices.Index(columns, "amount_vnd")
			values := strings.Split(m[2], ",")
			if i < 0 || len(values) != len(columns) {
				t.Errorf("%s: unparseable service_plans fixture %q", file, m[0])
				continue
			}
			if strings.TrimSpace(values[i]) != "0" {
				t.Errorf("%s: priced plan fixture omits original_amount_vnd (migration 24 CHECK): %q", file, m[0])
			}
		}
	}
}
