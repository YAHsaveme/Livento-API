package repository

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func TestTerminalCleanupMirrorExactIdentityAndConcurrentRefs(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, app *pgxpool.Pool, terminals domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		record := terminalRecord(s.Identity, func(r *executioncontract.TerminalRecord) {
			r.Cleanup = executioncontract.Cleanup{Status: executioncontract.CleanupSucceeded, Attempts: 3}
		})
		if _, err := terminals.RecordTerminal(ctx, record); err != nil {
			t.Fatal(err)
		}
		merger := NewPostgresTerminalOutcomeRepository(app).(*postgresTerminalOutcomeRepository)
		values := []executioncontract.Cleanup{
			{Status: executioncontract.CleanupSucceeded, Attempts: 1, Refs: executioncontract.CleanupRefs{Egress: sp("stopped")}},
			{Status: executioncontract.CleanupSucceeded, Attempts: 1, Refs: executioncontract.CleanupRefs{PlatformLive: sp("ended")}},
		}
		var wg sync.WaitGroup
		// Let both replicas reach the write boundary before releasing it.
		// With FOR UPDATE, replica two waits on replica one's row lock; without
		// it both read the old refs and one stale write violates the SQL guard.
		barrier, err := admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer barrier.Rollback(ctx)
		if _, err := barrier.Exec(ctx, `LOCK TABLE ai_runtime_terminal_outcomes IN SHARE MODE`); err != nil {
			t.Fatal(err)
		}
		var role string
		if err := app.QueryRow(ctx, `SELECT current_user`).Scan(&role); err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			wg.Add(1)
			go func(c executioncontract.Cleanup) {
				defer wg.Done()
				if _, err := merger.MergeTerminalCleanup(ctx, s.Identity, c); err != nil {
					t.Error(err)
				}
			}(value)
		}
		blocked := false
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			var n int
			if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename=$1 AND wait_event_type='Lock' AND query LIKE '%ai_runtime_terminal_outcomes%'`, role).Scan(&n); err != nil {
				t.Error(err)
				break
			}
			if n == 2 {
				blocked = true
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := barrier.Commit(ctx); err != nil {
			t.Error(err)
		}
		wg.Wait()
		if !blocked {
			t.Fatal("both replicas did not reach the cleanup write boundary")
		}
		got, err := terminals.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, s.Generation)
		if err != nil {
			t.Fatal(err)
		}
		if got.Cleanup.Refs.Egress == nil || got.Cleanup.Refs.PlatformLive == nil || got.Cleanup.Attempts != 3 || got.RecordHash != record.RecordHash || got.TerminalPhase != executioncontract.Ended {
			t.Fatalf("concurrent cleanup lost/rewrote core: %+v", got)
		}
		if n := countRows(t, admin, "ai_runtime_terminal_events", s.Identity); n != 2 {
			t.Fatalf("two equal-attempt ref events=%d", n)
		}
		for _, value := range values {
			if changed, err := merger.MergeTerminalCleanup(ctx, s.Identity, value); err != nil || changed {
				t.Fatalf("replay=%v,%v", changed, err)
			}
		}
		if _, err := merger.MergeTerminalCleanup(ctx, s.Identity, executioncontract.Cleanup{Status: executioncontract.CleanupRetrying, Attempts: 4}); err != nil {
			t.Fatal(err)
		}
		got, _ = terminals.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, s.Generation)
		if got.Cleanup.Status != executioncontract.CleanupSucceeded || got.Cleanup.Attempts != 4 {
			t.Fatal("API attempt progress must not regress Runtime success")
		}
		late := executioncontract.Cleanup{Status: executioncontract.CleanupFailed, Attempts: 1, LastErrorClass: sp("cleanup_failed")}
		if changed, err := merger.MergeTerminalCleanup(ctx, s.Identity, late); err != nil || !changed {
			t.Fatalf("late failure=%v,%v", changed, err)
		}
		got, _ = terminals.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, s.Generation)
		if got.Cleanup.Status != executioncontract.CleanupFailed || got.BusinessOutcome != executioncontract.OutcomeEnded || got.RecordHash != record.RecordHash || got.Cleanup.Attempts != 4 {
			t.Fatalf("late cleanup must preserve ENDED core: %+v", got)
		}
		wrong := s.Identity
		wrong.RuntimeSessionID = "other-runtime"
		if _, err := merger.MergeTerminalCleanup(ctx, wrong, late); !errors.Is(err, domain.ErrTerminalBindingMismatch) {
			t.Fatalf("wrong runtime=%v", err)
		}
		other := seedTerminalSession(t, admin)
		wrong = s.Identity
		wrong.TenantID = other.TenantID
		if _, err := merger.MergeTerminalCleanup(ctx, wrong, late); !errors.Is(err, domain.ErrTerminalNotFound) {
			t.Fatalf("cross tenant=%v", err)
		}
		wrong = s.Identity
		wrong.Generation = "other-generation"
		if _, err := merger.MergeTerminalCleanup(ctx, wrong, late); !errors.Is(err, domain.ErrTerminalNotFound) {
			t.Fatalf("other generation=%v", err)
		}
	})
}

func TestTerminalCleanupPagerIncludesRetiredP0AndPages(t *testing.T) {
	admin := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 4)
	ctx := context.Background()
	a, b := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET status='failed' WHERE tenant_id=$1`, a.TenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET status='stopped' WHERE tenant_id=$1`, b.TenantID); err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresAIRuntimeControlRepository(admin)
	found := map[string]bool{}
	after := ""
	for {
		page, err := repo.ListCleanupRuntimeSessionsAfter(ctx, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if page[0].ID <= after {
			t.Fatal("pager regressed")
		}
		after = page[0].ID
		found[page[0].StreamSessionID] = true
	}
	if !found[a.BusinessSessionID] || !found[b.BusinessSessionID] {
		t.Fatal("retired P0 lost")
	}
}
