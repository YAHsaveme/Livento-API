package usecase

import (
	"strings"
	"testing"
)

func TestLiveAvatarMigrationPersistsOnlyTenantSafeLifecycle(t *testing.T) {
	sql := readRootMigrationFile(t, "000023_liveavatar_lite_sessions.up.sql")
	required := []string{
		"CREATE TABLE liveavatar_sessions",
		"tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
		"stream_session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE",
		"mode VARCHAR(16) NOT NULL DEFAULT 'LITE'",
		"transport IN ('managed_livekit', 'livento_livekit')",
		"UNIQUE (tenant_id, idempotency_key)",
		"CREATE UNIQUE INDEX idx_liveavatar_sessions_active_stream",
		"ALTER TABLE liveavatar_sessions ENABLE ROW LEVEL SECURITY",
		"CREATE POLICY liveavatar_sessions_tenant_isolation",
	}
	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("LiveAvatar migration missing required fragment %q", fragment)
		}
	}
	tableDefinition := sql[strings.Index(sql, "CREATE TABLE liveavatar_sessions"):]
	tableDefinition = tableDefinition[:strings.Index(tableDefinition, ");")+2]
	for _, forbiddenColumn := range []string{
		"session_token",
		"livekit_client_token",
		"livekit_agent_token",
		"websocket_url",
		"api_key",
	} {
		if strings.Contains(strings.ToLower(tableDefinition), forbiddenColumn) {
			t.Fatalf("LiveAvatar table must not persist credential field %q", forbiddenColumn)
		}
	}
}
