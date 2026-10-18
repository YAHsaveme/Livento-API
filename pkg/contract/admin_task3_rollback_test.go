package contract

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func task3ColumnACL(sql, verb string) map[string]bool {
	out := map[string]bool{}
	re := regexp.MustCompile(`(?i)` + verb + ` SELECT\s*\(([^)]+)\)\s+ON\s+([^']+?)\s+(?:TO|FROM)\s+%I`)
	for _, m := range re.FindAllStringSubmatch(sql, -1) {
		for _, table := range strings.Split(m[2], ",") {
			for _, column := range strings.Split(m[1], ",") {
				out[strings.TrimPrefix(strings.TrimSpace(table), "public.")+"."+strings.TrimSpace(column)] = true
			}
		}
	}
	return out
}

func TestTask3ReviewMigrationDownOnlyAddedACL(t *testing.T) {
	previous := map[string]bool{}
	files, err := filepath.Glob("../../migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		n, err := strconv.Atoi(filepath.Base(file)[:6])
		if err != nil {
			t.Fatal(err)
		}
		if n < 51 || n > 70 {
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for grant := range task3ColumnACL(string(b), "GRANT") {
			previous[grant] = true
		}
	}
	up := readContractFile(t, "../../migrations/000071_customer_business_profiles.up.sql")
	down := readContractFile(t, "../../migrations/000071_customer_business_profiles.down.sql")
	revoked := task3ColumnACL(down, "REVOKE")
	for grant := range task3ColumnACL(up, "GRANT") {
		if previous[grant] && revoked[grant] {
			t.Errorf("rollback revokes surviving earlier-view dependency %s", grant)
		}
		if !previous[grant] && !revoked[grant] {
			t.Errorf("rollback leaves migration71-only column grant %s", grant)
		}
	}
	for grant := range revoked {
		if previous[grant] {
			t.Errorf("earlier privilege revoked: %s", grant)
		}
	}
	for _, table := range []string{"stream_sessions", "customer_feedback"} {
		if !strings.Contains(down, "DROP POLICY IF EXISTS platform_admin_customer_context_select ON public."+table) {
			t.Errorf("rollback leaves migration71 policy on %s", table)
		}
	}
	if !previous["stream_sessions.tenant_id"] || !previous["customer_feedback.user_id"] {
		t.Fatal("earlier ACL comparison fixture incomplete")
	}
	if strings.Contains(strings.ToUpper(down), "DROP TABLE") || strings.Contains(strings.ToUpper(up), "SECURITY DEFINER") {
		t.Fatal("rollback erases authoritative evidence or introduces mutation escape hatch")
	}
}
