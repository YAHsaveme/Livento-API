package repository

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/livento/livento/pkg/testsource"
)

func TestFacebookLiveBindingMigrationEnforcesCanonicalTenantScopedReservation(t *testing.T) {
	upPath := filepath.Join("..", "..", "..", "..", "migrations", "000041_facebook_live_lifecycle_bindings.up.sql")
	up, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	for _, fragment := range []string{
		"CREATE TABLE facebook_live_bindings",
		"FOREIGN KEY (tenant_id, session_id)",
		"REFERENCES stream_sessions (tenant_id, id)",
		"FOREIGN KEY (tenant_id, platform_connection_id)",
		"REFERENCES platform_connections (tenant_id, id)",
		"UNIQUE (tenant_id, session_id)",
		"UNIQUE (tenant_id, platform_connection_id, external_session_id)",
		"destination_id UUID REFERENCES platform_broadcast_destinations",
		"state IN ('creating', 'bound', 'published', 'ended', 'failed', 'reconciliation_required')",
		"ALTER TABLE facebook_live_bindings ENABLE ROW LEVEL SECURITY",
		"WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)",
	} {
		if !strings.Contains(string(up), fragment) {
			t.Errorf("migration missing %q", fragment)
		}
	}

	downPath := filepath.Join("..", "..", "..", "..", "migrations", "000041_facebook_live_lifecycle_bindings.down.sql")
	down, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatalf("read rollback migration: %v", err)
	}
	if !strings.Contains(string(down), "DROP TABLE IF EXISTS facebook_live_bindings") {
		t.Fatal("rollback does not remove the Facebook Live bindings table")
	}
}

func TestFacebookLiveBindingRepositoryPersistsOneCanonicalIDAndEncryptedDestinationReference(t *testing.T) {
	source, err := testsource.ReadGroup("facebook_live_binding_postgres.go")
	if err != nil {
		t.Fatalf("read repository: %v", err)
	}
	for _, fragment := range []string{
		"FOR UPDATE",
		"ON CONFLICT (tenant_id, session_id) DO NOTHING",
		"domain.FacebookLiveBindingStateReconciliationRequired",
		"platform_broadcast_destinations",
		"r.keyring.Encrypt(destinationURL, broadcastDestinationAAD",
		"UPDATE stream_sessions SET external_session_id = $3",
		"s.external_session_id = b.external_session_id",
	} {
		if !strings.Contains(string(source), fragment) {
			t.Errorf("repository missing canonical binding safeguard %q", fragment)
		}
	}
}

func TestFacebookLiveBindingRepositoryCompletesOnlyProviderValidatedUsableStates(t *testing.T) {
	source, err := testsource.ReadGroup("facebook_live_binding_postgres.go")
	if err != nil {
		t.Fatalf("read repository: %v", err)
	}
	for _, fragment := range []string{
		"state != domain.FacebookLiveBindingStateBound && state != domain.FacebookLiveBindingStatePublished",
		"provider_status = $4, state = $5",
		"strings.EqualFold(strings.TrimSpace(binding.ProviderStatus), \"VOD\")",
	} {
		if !strings.Contains(string(source), fragment) {
			t.Errorf("repository does not preserve provider lifecycle truth: missing %q", fragment)
		}
	}
}

func TestFacebookLiveBindingFeedsTheExistingCollectorAndEgressVaultByCanonicalReferences(t *testing.T) {
	collector, err := testsource.ReadGroup("live_comment_binding_postgres.go")
	if err != nil {
		t.Fatalf("read comment collector binding repository: %v", err)
	}
	for _, fragment := range []string{
		"btrim(s.external_session_id) AS external_live_id",
		"SELECT gen_random_uuid(), tenant_id, session_id, platform_connection_id",
		"external_account_id, connection_revision_at, external_live_id",
	} {
		if !strings.Contains(string(collector), fragment) {
			t.Errorf("collector does not resolve the canonical stream-session live ID: %q", fragment)
		}
	}

	egress, err := testsource.ReadGroup("broadcast_destination_postgres.go")
	if err != nil {
		t.Fatalf("read broadcast destination repository: %v", err)
	}
	for _, fragment := range []string{
		"ResolveBroadcastDestinations",
		"WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL",
		"r.keyring.Decrypt(",
		"broadcastDestinationAAD(tenantID, platform, destinationID)",
	} {
		if !strings.Contains(string(egress), fragment) {
			t.Errorf("egress does not resolve the tenant-scoped encrypted destination reference: %q", fragment)
		}
	}
}
