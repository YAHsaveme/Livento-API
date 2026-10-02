package repository

import (
	"github.com/livento/livento/pkg/testsource"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveCommentBindingMigrationEnforcesServerOwnedTenantBindingAndLease(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "migrations", "000029_platform_live_comment_bindings.up.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(raw)
	required := []string{
		"CREATE TABLE platform_live_comment_bindings",
		"FOREIGN KEY (tenant_id, session_id)",
		"REFERENCES stream_sessions (tenant_id, id)",
		"FOREIGN KEY (tenant_id, platform_connection_id)",
		"UNIQUE (tenant_id, session_id, platform)",
		"connection_revision_at TIMESTAMP WITH TIME ZONE NOT NULL",
		"lease_token UUID",
		"state IN ('discovering', 'active', 'backoff', 'auth_required', 'ended', 'disabled', 'failed')",
		"ALTER TABLE platform_live_comment_bindings ENABLE ROW LEVEL SECURITY",
		"WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)",
	}
	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Errorf("migration missing %q", fragment)
		}
	}
}

func TestBindingBounds(t *testing.T) {
	if got := boundedBindingLimit(0); got != 100 {
		t.Fatalf("default binding limit = %d", got)
	}
	if got := boundedBindingLimit(5000); got != 1000 {
		t.Fatalf("max binding limit = %d", got)
	}
	if got := boundedPollInterval(500 * time.Millisecond); got != time.Second {
		t.Fatalf("min poll interval = %v", got)
	}
	if got := boundedPollInterval(time.Hour); got != 10*time.Minute {
		t.Fatalf("max poll interval = %v", got)
	}
}

func TestFacebookBindingUsesExactServerOwnedLiveVideoAndReplicaSafeClaim(t *testing.T) {
	path := "live_comment_binding_postgres.go"
	raw, err := testsource.ReadGroup(path)
	if err != nil {
		t.Fatalf("read repository: %v", err)
	}
	source := string(raw)
	required := []string{
		"btrim(s.external_session_id) AS external_live_id",
		"c.id = s.platform_connection_id",
		"NULLIF(btrim(s.external_session_id), '') IS NOT NULL",
		"EXCLUDED.connection_revision_at > platform_live_comment_bindings.connection_revision_at",
		"session.status IN ('preparing', 'ready', 'live', 'paused')",
		"FOR UPDATE OF binding SKIP LOCKED",
		"lease_owner = CASE",
		"lease_token = CASE",
		"lease_until = CASE",
	}
	for _, fragment := range required {
		if !strings.Contains(source, fragment) {
			t.Errorf("Facebook binding repository missing %q", fragment)
		}
	}
}

func TestFacebookCommentQuarantineMigrationAndLeaseFenceAreDurable(t *testing.T) {
	migrationPath := filepath.Join("..", "..", "..", "..", "migrations", "000042_facebook_comment_quarantine.up.sql")
	raw, err := os.ReadFile(migrationPath)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	migration := string(raw)
	for _, fragment := range []string{
		"CREATE TABLE facebook_comment_quarantine",
		"UNIQUE (tenant_id, binding_id, source_comment_id)",
		"facebook_created_time_missing",
		"facebook_created_time_invalid",
		"ALTER TABLE facebook_comment_quarantine ENABLE ROW LEVEL SECURITY",
		"WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)",
	} {
		if !strings.Contains(migration, fragment) {
			t.Errorf("quarantine migration missing %q", fragment)
		}
	}

	source, err := testsource.ReadGroup("facebook_comment_quarantine_postgres.go")
	if err != nil {
		t.Fatalf("read quarantine repository: %v", err)
	}
	for _, fragment := range []string{
		"ensureFacebookCommentFence(ctx, tx, fence)",
		"ON CONFLICT (tenant_id, binding_id, source_comment_id) DO NOTHING",
		"ErrFacebookCommentQuarantineConflict",
	} {
		if !strings.Contains(string(source), fragment) {
			t.Errorf("quarantine repository missing %q", fragment)
		}
	}
}

func TestFacebookCursorCompletionRechecksCurrentBindingBeforeAdvancing(t *testing.T) {
	source, err := testsource.ReadGroup("live_comment_binding_postgres_complete_facebook_poll.go")
	if err != nil {
		t.Fatalf("read Facebook cursor completion repository: %v", err)
	}
	for _, fragment := range []string{
		"WITH authoritative AS",
		"binding.lease_token = $2",
		"binding.lease_until > $7",
		"binding.state IN ($9, $11)",
		"session.platform_connection_id = binding.platform_connection_id",
		"session.platform_account_id = binding.external_account_id",
		"btrim(COALESCE(session.external_session_id, '')) = binding.external_live_id",
		"connection.status = $10",
		"FOR KEY SHARE OF binding, session, connection",
	} {
		if !strings.Contains(string(source), fragment) {
			t.Errorf("Facebook cursor completion missing %q", fragment)
		}
	}
}
