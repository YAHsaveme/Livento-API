package repository

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/pkg/admincommand"
)

func TestM4MigrationSecurityAndParity(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "migrations")
	read := func(name string) string {
		t.Helper()
		b, e := os.ReadFile(filepath.Join(root, name))
		if e != nil {
			t.Fatal(e)
		}
		return strings.ToLower(string(b))
	}
	up := read("000073_customer_support_cases.up.sql")
	down := read("000073_customer_support_cases.down.sql")
	for _, clause := range []string{"public.tenant_members", "set search_path = pg_catalog, pg_temp", "allow_follow_up for share", "new.version<>old.version+1", "old.status='closed'", "security_barrier=true", "grant select(case_id,version,kind,operator_subject,status,priority,assignee,resolution_code,created_at)", "a.grantee<>c.relowner"} {
		if !strings.Contains(up, clause) {
			t.Errorf("missing support safety boundary %q", clause)
		}
	}
	for _, name := range []string{"customer_support_cases", "customer_support_case_events", "customer_support_command_receipts"} {
		if !strings.Contains(up, "alter table public."+name+" enable row level security") || !strings.Contains(down, "drop table if exists public."+name) {
			t.Errorf("RLS/down parity: %s", name)
		}
	}
	for _, name := range []string{"platform_admin_support_cases_v1", "platform_admin_support_events_v1"} {
		if !strings.Contains(down, "drop view if exists public."+name) {
			t.Errorf("missing down view: %s", name)
		}
	}
	// Owner writes follow the existing source-table owner model. It retains ACLs
	// and ordinary table-owner RLS bypass; Admin roles receive SELECT only.
	for _, bad := range []string{"force row level security", "security definer", "grant all", "create table public.support_messages", "create table public.customer_support_messages"} {
		if strings.Contains(up, bad) {
			t.Errorf("unsafe support migration clause %q", bad)
		}
	}
	if strings.Count(up, "execute function public.platform_admin_audit_append_only()") != 4 {
		t.Error("events/receipts must reject update/delete/truncate")
	}
	helper := read("000051_platform_admin_read_model.up.sql")
	if !strings.Contains(helper, "begin raise exception 'platform admin audit is append-only'; end;") {
		t.Fatal("shared append-only helper must exist before 73 and unconditionally reject edits")
	}
	if _, e := os.Stat(filepath.Join(root, "000072_customer_support_cases.up.sql")); !os.IsNotExist(e) {
		t.Fatal("M4 must not collide with canonical M2 migration 72")
	}
}

func TestM4RepositorySafeErrorMapping(t *testing.T) {
	for code, want := range map[string]error{"23505": admincommand.ErrConflict, "23503": admincommand.ErrNotFound, "23514": admincommand.ErrInvalid, "22P02": admincommand.ErrInvalid} {
		got := supportDBError(&pgconn.PgError{Code: code, Detail: "private source content"})
		if !errors.Is(got, want) || strings.Contains(got.Error(), "private") {
			t.Errorf("unsafe DB error mapping: %s", code)
		}
	}
}
