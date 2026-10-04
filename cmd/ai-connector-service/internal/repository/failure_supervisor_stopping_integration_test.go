package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// P1-5: a crash inside Stop leaves the row `stopping`; it must be listed and revertible.
func TestFailureSupervisorPostgresListsStaleStoppingRowsAndTheyCanBeResumed(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	stale := seedTerminalSession(t, admin)
	fresh := seedTerminalSession(t, admin)
	active := seedTerminalSession(t, admin)
	for _, s := range []terminalFixtureSession{stale, fresh} {
		if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET status = 'stopping' WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE ai_runtime_sessions DISABLE TRIGGER trg_ai_runtime_sessions_updated_at`,
		`UPDATE ai_runtime_sessions SET updated_at = now() - interval '20 minutes' WHERE tenant_id = '` + stale.TenantID + `' AND stream_session_id = '` + stale.BusinessSessionID + `'`,
		`ALTER TABLE ai_runtime_sessions ENABLE TRIGGER trg_ai_runtime_sessions_updated_at`} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	after := ""
	for {
		page, err := repo.ListStaleStoppingRuntimeSessionsAfter(ctx, time.Now().UTC().Add(-5*time.Minute), after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, s := range page {
			found[s.StreamSessionID] = true
			after = s.ID
		}
	}
	if !found[stale.BusinessSessionID] || found[fresh.BusinessSessionID] || found[active.BusinessSessionID] {
		t.Fatalf("only the stale stopping row may be listed: %v", found)
	}
	if _, err := repo.MarkRuntimeSessionStatus(ctx, stale.TenantID, stale.BusinessSessionID, domain.AIRuntimeSessionStatusActive, "stop_interrupted", time.Now()); err != nil {
		t.Fatalf("stopping -> active: %v", err)
	}
	var status string
	_ = admin.QueryRow(ctx, `SELECT status FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`, stale.TenantID, stale.BusinessSessionID).Scan(&status)
	if status != domain.AIRuntimeSessionStatusActive {
		t.Fatalf("status = %s", status)
	}
}
