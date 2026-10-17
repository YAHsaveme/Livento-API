package repository

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestPostgresDisconnectRefusesAPageThatALiveSessionUsesAndAuditsTheDisconnect(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	actor := uuid.NewString()
	ctx := domain.WithActor(t.Context(), actor)

	for _, status := range []string{"preparing", "ready", "live", "paused", "ending"} {
		if _, err := repo.db.Exec(t.Context(), `INSERT INTO stream_sessions (tenant_id, platform_connection_id, status) VALUES ($1,$2,$3)`, tenant, connection, status); err != nil {
			t.Fatal(err)
		}
		if err := repo.MarkConnectionDisconnected(ctx, tenant, connection); !errors.Is(err, domain.ErrConnectionInUse) {
			t.Fatalf("%s: want ErrConnectionInUse, got %v", status, err)
		}
		if _, err := repo.db.Exec(t.Context(), `DELETE FROM stream_sessions WHERE tenant_id = $1`, tenant); err != nil {
			t.Fatal(err)
		}
	}
	var status string
	if err := repo.db.QueryRow(t.Context(), `SELECT status FROM platform_connections WHERE id = $1`, connection).Scan(&status); err != nil || status == "disconnected" {
		t.Fatalf("a refused disconnect leaves the connection alone: %q %v", status, err)
	}
	if n := countRows(t, repo, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id = $1`, tenant); n != 0 {
		t.Fatalf("a refused disconnect writes no audit event, got %d", n)
	}

	// finished / canceled / another tenant's session do not block
	for _, status := range []string{"ended", "canceled", "failed", "draft"} {
		if _, err := repo.db.Exec(t.Context(), `INSERT INTO stream_sessions (tenant_id, platform_connection_id, status) VALUES ($1,$2,$3)`, tenant, connection, status); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.MarkConnectionDisconnected(ctx, tenant, connection); err != nil {
		t.Fatalf("idle sessions must not block: %v", err)
	}
	if n := countRows(t, repo, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id = $1 AND action = 'platform.disconnect' AND actor_user_id = $2 AND target_id = $3`, tenant, actor, connection); n != 1 {
		t.Fatalf("one disconnect event with the actor, got %d", n)
	}
	// a repeated (or concurrent, after the first commit) disconnect changes nothing and writes no second event
	if err := repo.MarkConnectionDisconnected(ctx, tenant, connection); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if n := countRows(t, repo, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id = $1 AND action = 'platform.disconnect'`, tenant); n != 1 {
		t.Fatalf("a repeated disconnect must not add an audit event, got %d", n)
	}
}

func TestPostgresDisconnectWithoutAnActorWritesNoAuditEvent(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	if err := repo.MarkConnectionDisconnected(t.Context(), tenant, connection); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, repo, `SELECT count(*) FROM tenant_audit_events WHERE tenant_id = $1`, tenant); n != 0 {
		t.Fatalf("system disconnects (no actor) are not tenant audit events, got %d", n)
	}
}

func countRows(t *testing.T, repo *postgresPlatformRepo, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := repo.db.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
