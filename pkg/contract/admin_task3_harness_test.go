package contract

import (
	"regexp"
	"strings"
	"testing"
)

// The official disposable harness must provision the second fresh schema
// boundary that A4/A2/session round-trip proofs require; otherwise those
// mandatory real-PostgreSQL gates can only fail.
func TestTask3PlatformAdminHarnessProvisionsMigrationDatabase(t *testing.T) {
	script := readContractFile(t, "../../scripts/test-platform-admin-postgres.sh")
	const shared, migration = "livento_028_verify", "livento_028_migration_verify"
	create := regexp.MustCompile(`docker exec[^\n]*"\$container" psql[^\n]*-d ` + shared + `[^\n]*CREATE DATABASE ` + migration + `\b`)
	if !create.MatchString(script) {
		t.Error("harness must create the distinct migration database inside the same disposable container")
	}
	loop := regexp.MustCompile(`(?s)for database in ` + shared + ` ` + migration + ` livento_completion_verify livento_notifications_verify; do\s*for migration in migrations/\*\.up\.sql; do\s*docker exec -i "\$container" psql -X -U postgres -d "\$database" -v ON_ERROR_STOP=1 --single-transaction < "\$migration" >/dev/null\s*done\s*done`)
	if !loop.MatchString(script) {
		t.Error("harness must apply every canonical up migration to all three isolated databases")
	}
	dsn := func(name, database string) string {
		return `export ` + name + `="postgres://postgres:$password@127.0.0.1:$port/` + database + `?sslmode=disable"`
	}
	for _, want := range []string{dsn("LIVENTO_028_TEST_DATABASE_URL", shared), dsn("LIVENTO_028_TEST_MIGRATION_DATABASE_URL", migration)} {
		if !strings.Contains(script, want) {
			t.Errorf("harness must export matching local DSN: %s", want)
		}
	}
	// Ephemeral credentials and the no-SKIP rule stay intact.
	for _, want := range []string{`password=$(openssl rand -hex 24)`, `container="livento-028-verify-$(openssl rand -hex 6)"`, `if grep -q -- '--- SKIP:' "$log"; then`, `trap cleanup EXIT`} {
		if !strings.Contains(script, want) {
			t.Errorf("harness lost safety guard: %s", want)
		}
	}
	// Runtime logins and the audit-retention down/up stay on the shared database only.
	if strings.Count(script, "CREATE ROLE platform_admin_test_") != 3 || strings.Contains(script, "-d "+migration+" ") {
		t.Error("migration database must not receive runtime logins or ad-hoc schema steps")
	}
}
