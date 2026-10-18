package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// MVP M2 live projection contract (static). Migration 000072 is reserved for
// M2's restricted per-execution projection; any later lane (Customer Care
// Lite included) takes the next free number. The view reuses the column grants
// and SELECT policies already held by the view owner (000051/000052/000071),
// so it adds no source grant, policy or bypass.
const (
	mvpM2MigrationNumber = 72
	mvpM2MigrationName   = "000072_platform_admin_business_executions"
	mvpM2ExecutionsView  = "platform_admin_business_executions_v1"
)

var migrationFileName = regexp.MustCompile(`^(\d{6})_([a-z0-9_]+)\.(up|down)\.sql$`)

func mvpM2Squash(raw []byte) string {
	return strings.ToLower(strings.Join(strings.Fields(string(raw)), ""))
}

func mvpM2ReadMigration(t *testing.T, direction string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", mvpM2MigrationName+"."+direction+".sql"))
	if err != nil {
		t.Fatalf("M2 projection migration %s.%s.sql missing: %v", mvpM2MigrationName, direction, err)
	}
	return mvpM2Squash(raw)
}

func TestMVPM2MigrationNumberRuling(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[int]string{}
	files := map[string]bool{}
	for _, e := range entries {
		m := migrationFileName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		base := m[1] + "_" + m[2]
		if prev, ok := names[n]; ok && prev != base {
			t.Fatalf("migration number %d claimed twice: %s and %s", n, prev, base)
		}
		names[n] = base
		files[e.Name()] = true
		if strings.Contains(m[2], "customer_care") && n <= mvpM2MigrationNumber {
			t.Fatalf("Customer Care Lite must take the next free number after M2's %06d: %s", mvpM2MigrationNumber, e.Name())
		}
	}
	for n := 1; n < mvpM2MigrationNumber; n++ {
		if names[n] == "" {
			t.Fatalf("migration sequence gap before M2 at %06d", n)
		}
	}
	if names[mvpM2MigrationNumber] != mvpM2MigrationName ||
		!files[mvpM2MigrationName+".up.sql"] || !files[mvpM2MigrationName+".down.sql"] {
		t.Fatalf("migration %06d must be M2 %s with up and down, got %q", mvpM2MigrationNumber, mvpM2MigrationName, names[mvpM2MigrationNumber])
	}
}

func TestMVPM2ExecutionProjectionMigrationIsRestricted(t *testing.T) {
	up := mvpM2ReadMigration(t, "up")
	for _, want := range []string{
		"setlocallock_timeout",
		"createviewpublic." + mvpM2ExecutionsView + "with(security_barrier=true)as",
		// One row per terminal execution, joined to the EXACT generation's media.
		"frompublic.ai_runtime_terminal_outcomest",
		"m.tenant_id=t.tenant_id", "m.stream_session_id=t.stream_session_id", "m.generation=t.generation",
		"s.tenant_id=t.tenant_id", "s.id=t.stream_session_id",
		"joinpublic.stream_sessionsson",
		// On-air starts only at exact-generation media evidence inside the
		// session/terminal bounds; otherwise NULL, never zero.
		"m.media_evidence_idisnotnull",
		"m.first_broadcast_at>=s.created_at",
		"m.first_broadcast_at<=t.terminal_at",
		"t.first_ai_broadcast",
		// Business finality comes from the session, outcome from the terminal record.
		"s.statusin('ended','failed','canceled')",
		"t.business_outcome",
		// Finality must use the globally latest terminal, before window filtering.
		"newer.tenant_id=t.tenant_id", "newer.stream_session_id=t.stream_session_id",
		"newer.generation<>t.generation", "newer.terminal_at>=t.terminal_at",
		// Ownership and the only grant: the restricted owner/reader pair.
		"'platform_admin_view_'||",
		"'platform_admin_read_'||",
		"alterviewpublic.%iownerto%i",
		"revokeallonpublic.%ifrompublic",
		"grantselectonpublic.%ito%i", "reader_role",
	} {
		if !strings.Contains(up, want) {
			t.Fatalf("M2 projection lost required clause %q", want)
		}
	}
	// No new source grant, policy, bypass or definer path; nothing for PUBLIC.
	for _, forbidden := range []string{"grantselect(", "createpolicy", "bypassrls", "securitydefiner", "security_invoker", "topublic", "withgrantoption", "alterrole", "createrole"} {
		if strings.Contains(up, forbidden) {
			t.Fatalf("M2 projection widened access with %q", forbidden)
		}
	}
	// No identity, payload, provider handle or credential column is projected.
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", mvpM2MigrationName+".up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	identifiers := strings.ToLower(string(raw))
	for _, forbidden := range []string{
		"runtime_session_id", "terminal_record_id", "record_hash", "command_id", "actor_id", "evidence_refs", "cleanup_refs",
		"first_playable_evidence_id", "external_live_id", "room_name", "egress_id", "avatar_identity", "opening_turn_id",
		"media_utterance_id", "destination_id", "binding_id", "platform_account_id", "platform_connection_id", "external_session_id",
		"metadata", "title", "description", "failure_reason", "cancellation_reason", "created_by", "t.name", "tenants.name",
		"email", "phone", "password", "token", "secret", "stream_key", "operating_scale", "organization_kind", "account_kind",
	} {
		if regexp.MustCompile(`(^|[^a-z0-9_])` + regexp.QuoteMeta(forbidden) + `([^a-z0-9_]|$)`).MatchString(identifiers) {
			t.Fatalf("M2 projection exposes forbidden source field %q", forbidden)
		}
	}
	down := mvpM2ReadMigration(t, "down")
	if !strings.Contains(down, "dropviewifexistspublic."+mvpM2ExecutionsView) {
		t.Fatal("M2 down migration must drop only the projection view")
	}
	// The source column grants belong to 000051/000052/000071 views; revoking
	// them here would break those views after a down/up cycle.
	for _, forbidden := range []string{"revokeselect(", "droppolicy", "droprole"} {
		if strings.Contains(down, forbidden) {
			t.Fatalf("M2 down migration touches shared grants with %q", forbidden)
		}
	}
}

func TestMVPM2LiveMetricsReadOnlyThroughProjection(t *testing.T) {
	raw, err := os.ReadFile("business.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, "public."+mvpM2ExecutionsView) {
		t.Fatal("business read does not use the M2 per-execution projection")
	}
	// The read role has no source-table access; the read path must stay on views.
	for _, table := range []string{"public.ai_runtime_terminal_outcomes", "public.p0_media_sessions", "public.stream_sessions", "public.tenants"} {
		if strings.Contains(src, table) {
			t.Fatalf("business read bypasses restricted views via %s", table)
		}
	}
	// Week four is the half-open [21d, 28d) after the shop's first qualifying live.
	for _, bound := range []string{"interval '21 days'", "interval '28 days'"} {
		if !strings.Contains(src, bound) {
			t.Fatalf("week-four retention lost bound %s", bound)
		}
	}
	for _, id := range []string{"successful_sessions_count", "failed_sessions_count", "ai_live_hours_per_shop_week", "shops_live_week4", "live_retention_week4"} {
		if !strings.Contains(src, `"`+id+`"`) {
			t.Fatalf("business read does not emit %s", id)
		}
	}
}
