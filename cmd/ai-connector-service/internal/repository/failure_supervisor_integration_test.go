package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-020 repository additions against a real PostgreSQL (same LIVENTO_019_TEST_* databases as
// the terminal suite; the runtime-session table is owned by the migrator, so the session
// repository runs as the owner, exactly as in the deployment).

func ownerSessionsRepo(t *testing.T) (*postgresAIRuntimeControlRepository, *pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	admin := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 4)
	owner := terminalPool(t, "LIVENTO_019_TEST_OWNER_DATABASE_URL", 4)
	requireUnprivileged(t, owner)
	return NewPostgresAIRuntimeControlRepository(owner), admin, owner
}

func TestFailureSupervisorPostgresMarkRuntimeSessionLostIsAGenerationFencedCompareAndSwap(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	at := time.Now().UTC()

	if changed, err := repo.MarkRuntimeSessionLost(ctx, s.TenantID, s.BusinessSessionID, "another-generation", "runtime_lost", at); err != nil || changed {
		t.Fatalf("a newer or older generation must not be touched: changed=%v err=%v", changed, err)
	}
	changed, err := repo.MarkRuntimeSessionLost(ctx, s.TenantID, s.BusinessSessionID, s.Generation, "runtime_lost", at)
	if err != nil || !changed {
		t.Fatalf("first mark: changed=%v err=%v", changed, err)
	}
	var status, lastError string
	var stopped *time.Time
	if err := admin.QueryRow(ctx, `SELECT status, COALESCE(last_error, ''), stopped_at FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`,
		s.TenantID, s.BusinessSessionID).Scan(&status, &lastError, &stopped); err != nil {
		t.Fatal(err)
	}
	if status != domain.AIRuntimeSessionStatusFailed || lastError != "runtime_lost" || stopped == nil {
		t.Fatalf("row = %s %q %v", status, lastError, stopped)
	}
	if changed, err := repo.MarkRuntimeSessionLost(ctx, s.TenantID, s.BusinessSessionID, s.Generation, "runtime_lost", at); err != nil || changed {
		t.Fatalf("a repeat is a no-op: changed=%v err=%v", changed, err)
	}
	// a stopped session is never rewritten to failed
	stoppedSession := seedTerminalSession(t, admin)
	if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET status = 'stopped' WHERE tenant_id = $1 AND stream_session_id = $2`, stoppedSession.TenantID, stoppedSession.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if changed, _ := repo.MarkRuntimeSessionLost(ctx, stoppedSession.TenantID, stoppedSession.BusinessSessionID, stoppedSession.Generation, "x", at); changed {
		t.Fatal("a stopped row must not become failed")
	}
	// stopping (a Stop that never finished) is retired
	stopping := seedTerminalSession(t, admin)
	if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET status = 'stopping' WHERE tenant_id = $1 AND stream_session_id = $2`, stopping.TenantID, stopping.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if changed, err := repo.MarkRuntimeSessionLost(ctx, stopping.TenantID, stopping.BusinessSessionID, stopping.Generation, "runtime_lost", at); err != nil || !changed {
		t.Fatalf("stopping must be retired: changed=%v err=%v", changed, err)
	}
	// another tenant's id is not matched
	other := seedTerminalSession(t, admin)
	if changed, _ := repo.MarkRuntimeSessionLost(ctx, uuid.NewString(), other.BusinessSessionID, other.Generation, "x", at); changed {
		t.Fatal("a wrong tenant must not match")
	}
}

func TestFailureSupervisorPostgresListsOnlyStaleStartingRowsWithKeysetPaging(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	old := seedTerminalSession(t, admin)
	fresh := seedTerminalSession(t, admin)
	active := seedTerminalSession(t, admin) // stays active: never listed
	cutoff := time.Now().UTC().Add(-15 * time.Minute)
	for _, s := range []terminalFixtureSession{old, fresh} {
		if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET status = 'starting' WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
			t.Fatal(err)
		}
	}
	// the updated_at trigger rewrites the column on UPDATE, so age the row with the trigger disabled
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE ai_runtime_sessions DISABLE TRIGGER trg_ai_runtime_sessions_updated_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE ai_runtime_sessions SET updated_at = now() - interval '20 minutes' WHERE tenant_id = $1 AND stream_session_id = $2`, old.TenantID, old.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `ALTER TABLE ai_runtime_sessions ENABLE TRIGGER trg_ai_runtime_sessions_updated_at`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var seen []string
	after := ""
	for {
		page, err := repo.ListStaleStartingRuntimeSessionsAfter(ctx, cutoff, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, s := range page {
			seen = append(seen, s.StreamSessionID)
			after = s.ID
		}
	}
	found := map[string]bool{}
	for _, id := range seen {
		found[id] = true
	}
	if !found[old.BusinessSessionID] {
		t.Fatal("an old starting row must be listed")
	}
	if found[fresh.BusinessSessionID] || found[active.BusinessSessionID] {
		t.Fatal("a recent starting row and an active row must not be listed")
	}
	// the compare-and-swap that fails it exists already and is the one the supervisor uses
	if _, err := repo.MarkRuntimeSessionStatus(ctx, old.TenantID, old.BusinessSessionID, domain.AIRuntimeSessionStatusFailed, "runtime_start_timeout", time.Now()); err != nil {
		t.Fatalf("starting -> failed: %v", err)
	}
	if _, err := repo.MarkRuntimeSessionStatus(ctx, old.TenantID, old.BusinessSessionID, domain.AIRuntimeSessionStatusFailed, "again", time.Now()); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("a second failure must lose the compare-and-swap: %v", err)
	}
}

func TestFailureSupervisorPostgresMarkTerminalReconciledIsWriteOnceAndTenantScoped(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		reconciler, ok := repo.(domain.TerminalReconciler)
		if !ok {
			t.Fatal("the Postgres terminal repository must implement TerminalReconciler")
		}
		s := seedTerminalSession(t, admin)
		sup := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: s.Identity, Class: executioncontract.FailureRuntimeLost,
			DetectedAt: time.Now().UTC()})
		if _, err := repo.RecordTerminal(ctx, sup); err != nil {
			t.Fatal(err)
		}
		first := time.Now().UTC().Truncate(time.Microsecond)
		if err := reconciler.MarkTerminalReconciled(ctx, s.TenantID, s.BusinessSessionID, s.Generation, first); err != nil {
			t.Fatal(err)
		}
		if err := reconciler.MarkTerminalReconciled(ctx, s.TenantID, s.BusinessSessionID, s.Generation, first.Add(time.Hour)); err != nil {
			t.Fatalf("a repeat must be a no-op, not an error: %v", err)
		}
		got, err := repo.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, s.Generation)
		if err != nil || got.ReconciledAt == nil || !got.ReconciledAt.Equal(first) {
			t.Fatalf("reconciled_at must be the first write: %+v %v", got, err)
		}
		if got.Source != executioncontract.SourceAPISupervisor || got.BusinessOutcome != executioncontract.OutcomeFailed || got.TerminalPhase != executioncontract.Failed {
			t.Fatalf("the stored core must be untouched: %+v", got.TerminalRecord)
		}
		// another tenant cannot reconcile it
		victim := seedTerminalSession(t, admin)
		if _, err := repo.RecordTerminal(ctx, executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: victim.Identity,
			Class: executioncontract.FailureRuntimeLost, DetectedAt: time.Now().UTC()})); err != nil {
			t.Fatal(err)
		}
		if err := reconciler.MarkTerminalReconciled(ctx, s.TenantID, victim.BusinessSessionID, victim.Generation, first); err != nil {
			t.Fatalf("a cross-tenant call must change nothing, not fail loudly: %v", err)
		}
		v, _ := repo.GetTerminal(ctx, victim.TenantID, victim.BusinessSessionID, victim.Generation)
		if v == nil || v.ReconciledAt != nil {
			t.Fatalf("a foreign tenant reconciled another tenant's record: %+v", v)
		}
		if err := reconciler.MarkTerminalReconciled(ctx, "not-a-uuid", s.BusinessSessionID, s.Generation, first); err == nil {
			t.Fatal("a malformed tenant must be refused")
		}
	})
}

func TestFailureSupervisorPostgresSupervisorRecordFollowsTheFrozenPrecedence(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		// a supervisor FAILED stands against a late Runtime success
		failed := seedTerminalSession(t, admin)
		sup := executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: failed.Identity, Class: executioncontract.FailureRuntimeLost,
			DetectedAt: time.Now().UTC()})
		created, err := repo.RecordTerminal(ctx, sup)
		if err != nil || created.Status != "created" {
			t.Fatalf("create: %+v %v", created, err)
		}
		replay, err := repo.RecordTerminal(ctx, sup)
		if err != nil || replay.Status != "replayed" {
			t.Fatalf("a retry after a crash must replay: %+v %v", replay, err)
		}
		_, err = repo.RecordTerminal(ctx, terminalRecord(failed.Identity, nil))
		var rej *domain.TerminalRejection
		if !errors.As(err, &rej) || rej.Audit != executioncontract.AuditLateSuccess || rej.Existing.Source != executioncontract.SourceAPISupervisor {
			t.Fatalf("late success after a supervisor FAILED: %v", err)
		}
		// a supervisor failure after ENDED is cleanup evidence only
		ended := seedTerminalSession(t, admin)
		if _, err := repo.RecordTerminal(ctx, terminalRecord(ended.Identity, nil)); err != nil {
			t.Fatal(err)
		}
		_, err = repo.RecordTerminal(ctx, executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: ended.Identity,
			Class: executioncontract.FailureRuntimeLost, DetectedAt: time.Now().UTC()}))
		if !errors.As(err, &rej) || rej.Existing.BusinessOutcome != executioncontract.OutcomeEnded || rej.Existing.Cleanup.Status != executioncontract.CleanupFailed {
			t.Fatalf("ENDED must stay ENDED with cleanup failed: %v %+v", err, rej)
		}
		// a stale generation can never write a terminal for the current one
		stale := failed.Identity
		stale.Generation = uuid.NewString()
		_, err = repo.RecordTerminal(ctx, executioncontract.BuildSupervisorTerminal(executioncontract.SupervisorFault{Identity: stale,
			Class: executioncontract.FailureRuntimeLost, DetectedAt: time.Now().UTC()}))
		if err == nil {
			t.Fatal("a record for a generation that is not bound must be refused")
		}
	})
}
