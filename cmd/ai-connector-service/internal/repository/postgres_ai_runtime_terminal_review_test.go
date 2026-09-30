package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// Regression tests for the Codex review of P0-FB-019 (Critical 1, High 2 and 6).

func TestTerminalWriterDerivesTheTenantFromTheMappingNeverFromTheBody(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		a, b := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
		claims := map[string]executioncontract.Identity{
			"tenant B claims tenant A's session":   {TenantID: b.TenantID, BusinessSessionID: a.BusinessSessionID, RuntimeSessionID: a.RuntimeSessionID, Generation: a.Generation},
			"tenant A claims tenant B's session":   {TenantID: a.TenantID, BusinessSessionID: b.BusinessSessionID, RuntimeSessionID: a.RuntimeSessionID, Generation: a.Generation},
			"tenant B claims A's runtime id":       {TenantID: b.TenantID, BusinessSessionID: b.BusinessSessionID, RuntimeSessionID: a.RuntimeSessionID, Generation: a.Generation},
			"right tenant, other tenant's runtime": {TenantID: a.TenantID, BusinessSessionID: a.BusinessSessionID, RuntimeSessionID: b.RuntimeSessionID, Generation: b.Generation},
		}
		for name, identity := range claims {
			_, err := repo.RecordTerminal(ctx, terminalRecord(identity, nil))
			if !errors.Is(err, domain.ErrTerminalBindingMismatch) {
				t.Errorf("%s: %v", name, err)
			}
		}
		for _, table := range []string{"ai_runtime_terminal_outcomes", "ai_runtime_terminal_events"} {
			for _, s := range []terminalFixtureSession{a, b} {
				if n := countRows(t, admin, table, s.Identity); n != 0 {
					t.Errorf("%s holds %d rows after rejected forged records", table, n)
				}
			}
		}
		if _, err := repo.RecordTerminal(ctx, terminalRecord(a.Identity, nil)); err != nil {
			t.Fatalf("the true binding is accepted: %v", err)
		}
		var tenant string
		if err := admin.QueryRow(ctx, `SELECT tenant_id::text FROM ai_runtime_terminal_outcomes WHERE stream_session_id = $1`, a.BusinessSessionID).Scan(&tenant); err != nil || tenant != a.TenantID {
			t.Fatalf("stored under %q (%v), want the mapped tenant", tenant, err)
		}
	})
}

func TestTerminalBindLookupIsNarrowPinnedAndExecutableOnlyByGrant(t *testing.T) {
	admin := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 2)
	ctx := context.Background()
	var definer bool
	var config []string
	if err := admin.QueryRow(ctx, `SELECT prosecdef, COALESCE(proconfig, '{}') FROM pg_proc WHERE proname = 'ai_runtime_terminal_bind'`).Scan(&definer, &config); err != nil || !definer {
		t.Fatalf("bind must be SECURITY DEFINER: %v %v", definer, err)
	}
	pinned := false
	for _, c := range config {
		pinned = pinned || c == "search_path=pg_catalog, pg_temp"
	}
	if !pinned {
		t.Fatalf("search_path is not pinned: %v", config)
	}
	var public bool
	if err := admin.QueryRow(ctx, `SELECT has_function_privilege('public', 'ai_runtime_terminal_bind(text, text)', 'EXECUTE')`).Scan(&public); err != nil || public {
		t.Fatalf("PUBLIC must not execute bind: %v %v", public, err)
	}
	if _, err := admin.Exec(ctx, `DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 't019_other') THEN CREATE ROLE t019_other NOSUPERUSER NOBYPASSRLS; END IF; END $$`); err != nil {
		t.Fatal(err)
	}
	tx, err := admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE t019_other`); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	_, err = tx.Exec(ctx, `SELECT * FROM ai_runtime_terminal_bind('x', 'y')`)
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("a role without EXECUTE must be refused: %v", err)
	}
}

func TestTerminalStaleGenerationCannotCommitAfterAConcurrentRestart(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		// Hold the terminal table so RecordTerminal stalls AFTER its binding check.
		blocker, err := admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = blocker.Rollback(ctx) }()
		if _, err := blocker.Exec(ctx, `LOCK TABLE ai_runtime_terminal_outcomes IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := repo.RecordTerminal(ctx, terminalRecord(s.Identity, nil))
			done <- err
		}()
		time.Sleep(500 * time.Millisecond)

		// A restart rewrites the mapping. It must wait for the in-flight terminal transaction.
		restart, err := admin.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = restart.Rollback(ctx) }()
		if _, err := restart.Exec(ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
			t.Fatal(err)
		}
		_, err = restart.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = jsonb_set(metadata, '{execution_generation}', '"restarted"') WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("the mapping changed under an in-flight terminal transaction: %v", err)
		}

		if err := blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("record: %v", err)
		}
		if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = jsonb_set(metadata, '{execution_generation}', '"restarted"') WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
			t.Fatal(err)
		}
		stale := terminalRecord(s.Identity, func(r *executioncontract.TerminalRecord) { r.ReasonCode = executioncontract.ReasonMerchantEmergencyEnd })
		var rej *domain.TerminalRejection
		if _, err := repo.RecordTerminal(ctx, stale); !errors.As(err, &rej) {
			t.Fatalf("after the restart the old generation only gets an audited rejection: %v", err)
		}
	})
}

func TestTerminalGuardRefusesEveryForbiddenUpdateAndHistoryCannotBeDeleted(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		if _, err := repo.RecordTerminal(ctx, terminalRecord(s.Identity, nil)); err != nil {
			t.Fatal(err)
		}
		update := func(set string) error {
			_, err := admin.Exec(ctx, `UPDATE ai_runtime_terminal_outcomes SET `+set+` WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID)
			return err
		}
		mustAllow := func(set string) {
			t.Helper()
			if err := update(set); err != nil {
				t.Fatalf("%s: %v", set, err)
			}
		}
		mustRefuse := func(set string) {
			t.Helper()
			if err := update(set); err == nil {
				t.Fatalf("allowed: %s", set)
			}
		}
		mustAllow(`cleanup_status = 'retrying', cleanup_attempts = 1, cleanup_last_error_class = 'egress',
			cleanup_refs = '{"media":"m1","egress":null}'::jsonb, evidence_refs = '{"last_execution_sequence":5,"ledger_ref":null}'::jsonb`)
		mustRefuse(`cleanup_status = 'pending'`)                             // retrying -> pending reversal
		mustRefuse(`cleanup_attempts = 0`)                                   // attempts decrease
		mustRefuse(`cleanup_last_error_class = NULL`)                        // error erased
		mustRefuse(`cleanup_last_error_class = 'other'`)                     // error rewritten while not failing
		mustRefuse(`cleanup_refs = '{}'::jsonb`)                             // ref removed
		mustRefuse(`cleanup_refs = '{"media":"m2"}'::jsonb`)                 // ref replaced
		mustRefuse(`evidence_refs = '{"last_execution_sequence":3}'::jsonb`) // sequence shrinks
		mustAllow(`evidence_refs = '{"last_execution_sequence":6,"ledger_ref":"l1"}'::jsonb`)
		mustRefuse(`evidence_refs = '{"last_execution_sequence":6,"ledger_ref":"l2"}'::jsonb`) // frozen once set
		mustAllow(`cleanup_status = 'succeeded'`)
		mustRefuse(`cleanup_status = 'retrying'`)
		mustAllow(`cleanup_status = 'failed', cleanup_last_error_class = 'cleanup_failed'`) // late failure after ENDED
		mustRefuse(`cleanup_status = 'succeeded'`)
		mustRefuse(`cleanup_attempts = 9`)
		mustRefuse(`cleanup_last_error_class = 'again'`)
		mustRefuse(`business_outcome = 'FAILED'`)

		var pgErr *pgconn.PgError
		_, err := admin.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, s.TenantID)
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Fatalf("deleting a tenant must not cascade away terminal history: %v", err)
		}
		if n := countRows(t, admin, "ai_runtime_terminal_outcomes", s.Identity); n != 1 {
			t.Fatalf("history rows = %d", n)
		}
	})
}
