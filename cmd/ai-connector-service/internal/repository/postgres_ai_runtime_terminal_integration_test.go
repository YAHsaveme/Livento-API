package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 durable terminal outcomes against a real, disposable PostgreSQL
// with the full migration chain applied.
//
//	LIVENTO_019_TEST_DATABASE_URL        superuser, used ONLY to seed and to inspect
//	LIVENTO_019_TEST_OWNER_DATABASE_URL  non-superuser, non-BYPASSRLS TABLE OWNER (the migrator)
//	LIVENTO_019_TEST_APP_DATABASE_URL    non-superuser, non-BYPASSRLS, granted per docs/runbooks/terminal-outcomes.md
//
// Every behavior test runs once per non-superuser role: a superuser or
// BYPASSRLS role would pass the tenant tests vacuously, so the roles are
// verified before use.
func terminalTestURL(t *testing.T, key string) string {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skipf("set %s for the P0-FB-019 terminal-outcome suite", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || !strings.HasPrefix(parsed.Path, "/livento_019_") {
		t.Fatalf("%s must point at a loopback livento_019_* database", key)
	}
	return raw
}

func terminalPool(t *testing.T, key string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(terminalTestURL(t, key))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = maxConns
	db, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func requireUnprivileged(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	var super, bypass bool
	if err := db.QueryRow(context.Background(), `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass); err != nil {
		t.Fatal(err)
	}
	if super || bypass {
		t.Fatalf("role must be NOSUPERUSER NOBYPASSRLS (super=%v bypass=%v): RLS tests would pass vacuously", super, bypass)
	}
}

type terminalFixtureSession struct {
	executioncontract.Identity
}

func seedTerminalSession(t *testing.T, admin *pgxpool.Pool) terminalFixtureSession {
	t.Helper()
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tenant, owner, host, config, stream, generation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	runtime := "rt-" + stream
	exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@019.test")
	exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, owner)
	exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
	exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, '019', 'account-1', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, stream, tenant, host, config)
	exec(`INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
		VALUES ($1, $2, $3, $4, $5, $7, repeat('a', 64), 'active', jsonb_build_object('execution_contract', 'p0.execution.v1', 'execution_generation', $6::text))`,
		tenant, stream, host, config, runtime, generation, "k-"+stream)
	return terminalFixtureSession{executioncontract.Identity{TenantID: tenant, BusinessSessionID: stream, RuntimeSessionID: runtime, Generation: generation}}
}

func sp(s string) *string { return &s }

func terminalRecord(id executioncontract.Identity, mutate func(*executioncontract.TerminalRecord)) executioncontract.TerminalRecord {
	at := time.Now().UTC().Truncate(time.Microsecond)
	r := executioncontract.TerminalRecord{
		Identity: id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceMerchantCommand,
		CommandRef:       &executioncontract.CommandRef{CommandID: "cmd-end-1", ActorID: "owner-1"},
		TerminalSequence: 12, FirstAIBroadcast: true, FirstPlayableEvidenceID: sp("media-1"),
		StopRequestedAt: &at, TerminalAt: at, RecordedAt: at,
		Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending},
	}
	if mutate != nil {
		mutate(&r)
	}
	return r.Seal()
}

func failedRecord(id executioncontract.Identity, class executioncontract.FailureClass) executioncontract.TerminalRecord {
	return terminalRecord(id, func(r *executioncontract.TerminalRecord) {
		r.TerminalPhase, r.ReasonCode, r.BusinessOutcome = executioncontract.Failed, executioncontract.ReasonExecutionFailed, executioncontract.OutcomeFailed
		r.FailureClass, r.Source, r.CommandRef = &class, executioncontract.SourceRuntime, nil
	})
}

func forEachTerminalRole(t *testing.T, body func(t *testing.T, admin *pgxpool.Pool, app *pgxpool.Pool, repo domain.TerminalOutcomeRepository)) {
	admin := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 4)
	for _, role := range []struct{ name, key string }{
		{"owner", "LIVENTO_019_TEST_OWNER_DATABASE_URL"},
		{"app", "LIVENTO_019_TEST_APP_DATABASE_URL"},
	} {
		t.Run(role.name, func(t *testing.T) {
			app := terminalPool(t, role.key, 8)
			requireUnprivileged(t, app)
			body(t, admin, app, NewPostgresTerminalOutcomeRepository(app))
		})
	}
}

func countRows(t *testing.T, admin *pgxpool.Pool, table string, id executioncontract.Identity) int {
	t.Helper()
	var n int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM `+table+` WHERE tenant_id = $1 AND stream_session_id = $2`, id.TenantID, id.BusinessSessionID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTerminalRecordCreateReplayAndSingleRecordPerGeneration(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		rec := terminalRecord(s.Identity, nil)
		first, err := repo.RecordTerminal(ctx, rec)
		if err != nil || first.Status != "created" || first.Record.RecordHash != rec.RecordHash || first.Record.ReconciledAt != nil {
			t.Fatalf("create: %+v %v", first, err)
		}
		again, err := repo.RecordTerminal(ctx, rec)
		if err != nil || again.Status != "replayed" || again.CleanupUpdated || again.Record.TerminalRecordID != first.Record.TerminalRecordID {
			t.Fatalf("duplicate must return the same record: %+v %v", again, err)
		}
		if !again.Record.RecordedAt.Equal(rec.RecordedAt) || again.Record.CommandRef == nil || again.Record.CommandRef.CommandID != "cmd-end-1" {
			t.Fatalf("stored record lost fields: %+v", again.Record)
		}
		if n := countRows(t, admin, "ai_runtime_terminal_outcomes", s.Identity); n != 1 {
			t.Fatalf("rows = %d", n)
		}
		got, err := repo.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, s.Generation)
		if err != nil || got.RecordHash != rec.RecordHash {
			t.Fatalf("reader: %+v %v", got, err)
		}
		latest, err := repo.LatestTerminal(ctx, s.TenantID, s.BusinessSessionID)
		if err != nil || latest.TerminalRecordID != rec.TerminalRecordID {
			t.Fatalf("latest: %+v %v", latest, err)
		}
		if _, err := repo.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, "other-generation"); !errors.Is(err, domain.ErrTerminalNotFound) {
			t.Fatalf("missing generation: %v", err)
		}
	})
}

func TestTerminalPrecedenceIsDurableAndAudited(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()

		// Late success after FAILED is rejected, FAILED stays, the attempt is audited.
		failed := seedTerminalSession(t, admin)
		if _, err := repo.RecordTerminal(ctx, failedRecord(failed.Identity, executioncontract.FailureRuntimeError)); err != nil {
			t.Fatal(err)
		}
		lateSuccess := terminalRecord(failed.Identity, nil)
		_, err := repo.RecordTerminal(ctx, lateSuccess)
		var rej *domain.TerminalRejection
		if !errors.As(err, &rej) || rej.Reason != executioncontract.ReasonAlreadyTerminal || rej.Audit != executioncontract.AuditLateSuccess ||
			rej.Existing.TerminalPhase != executioncontract.Failed || rej.Existing.BusinessOutcome != executioncontract.OutcomeFailed {
			t.Fatalf("late success: %v", err)
		}
		if _, err = repo.RecordTerminal(ctx, lateSuccess); !errors.As(err, &rej) {
			t.Fatalf("second late success: %v", err)
		}
		var events int
		_ = admin.QueryRow(ctx, `SELECT count(*) FROM ai_runtime_terminal_events WHERE tenant_id = $1 AND kind = 'late_success'`, failed.TenantID).Scan(&events)
		if events != 1 {
			t.Fatalf("repeated late success must audit once, got %d", events)
		}

		// Late failure after ENDED: ENDED preserved, cleanup.status=failed, audited.
		ended := seedTerminalSession(t, admin)
		if _, err := repo.RecordTerminal(ctx, terminalRecord(ended.Identity, nil)); err != nil {
			t.Fatal(err)
		}
		_, err = repo.RecordTerminal(ctx, failedRecord(ended.Identity, executioncontract.FailureCleanupFailed))
		if !errors.As(err, &rej) || rej.Audit != executioncontract.AuditLateFailure ||
			rej.Existing.TerminalPhase != executioncontract.Ended || rej.Existing.BusinessOutcome != executioncontract.OutcomeEnded ||
			rej.Existing.Cleanup.Status != executioncontract.CleanupFailed {
			t.Fatalf("late failure: %+v %v", rej, err)
		}
		stored, _ := repo.GetTerminal(ctx, ended.TenantID, ended.BusinessSessionID, ended.Generation)
		if stored.TerminalPhase != executioncontract.Ended || stored.Cleanup.LastErrorClass == nil || *stored.Cleanup.LastErrorClass != "cleanup_failed" {
			t.Fatalf("ENDED must survive a late failure: %+v", stored)
		}

		// A different terminal of the same phase never rewrites the first.
		emergency := terminalRecord(ended.Identity, func(r *executioncontract.TerminalRecord) {
			r.ReasonCode = executioncontract.ReasonMerchantEmergencyEnd
		})
		if _, err = repo.RecordTerminal(ctx, emergency); !errors.As(err, &rej) || rej.Audit != executioncontract.AuditConflictingTerminal {
			t.Fatalf("conflicting terminal: %v", err)
		}
		stored, _ = repo.GetTerminal(ctx, ended.TenantID, ended.BusinessSessionID, ended.Generation)
		if stored.ReasonCode != executioncontract.ReasonNormalEnd {
			t.Fatalf("first durable terminal must win: %s", stored.ReasonCode)
		}
		if n := countRows(t, admin, "ai_runtime_terminal_outcomes", ended.Identity); n != 1 {
			t.Fatalf("rows = %d", n)
		}
	})
}

func TestTerminalCleanupRetriesAreRecordedSeparatelyAndMonotonically(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		base := terminalRecord(s.Identity, nil)
		if _, err := repo.RecordTerminal(ctx, base); err != nil {
			t.Fatal(err)
		}
		withCleanup := func(status executioncontract.CleanupStatus, attempts int, media string) executioncontract.TerminalRecord {
			r := base
			r.Cleanup = executioncontract.Cleanup{Status: status, Attempts: attempts}
			r.Cleanup.Refs.Media = sp(media)
			return r
		}
		out, err := repo.RecordTerminal(ctx, withCleanup(executioncontract.CleanupRetrying, 2, "media:1"))
		if err != nil || out.Status != "replayed" || !out.CleanupUpdated || out.Record.Cleanup.Attempts != 2 || out.Record.RecordHash != base.RecordHash {
			t.Fatalf("retry 2: %+v %v", out, err)
		}
		out, err = repo.RecordTerminal(ctx, withCleanup(executioncontract.CleanupRetrying, 1, "media:0"))
		if err != nil || out.CleanupUpdated || out.Record.Cleanup.Attempts != 2 || *out.Record.Cleanup.Refs.Media != "media:1" {
			t.Fatalf("an older attempt must be ignored: %+v %v", out, err)
		}
		out, err = repo.RecordTerminal(ctx, withCleanup(executioncontract.CleanupFailed, 5, "media:2"))
		if err != nil || out.Record.Cleanup.Status != executioncontract.CleanupFailed || *out.Record.Cleanup.Refs.Media != "media:1" {
			t.Fatalf("exhaustion: %+v %v", out, err)
		}
		out, err = repo.RecordTerminal(ctx, withCleanup(executioncontract.CleanupSucceeded, 6, "media:3"))
		if err != nil || out.CleanupUpdated || out.Record.Cleanup.Status != executioncontract.CleanupFailed || out.Record.TerminalPhase != executioncontract.Ended {
			t.Fatalf("failed cleanup is final and ENDED is preserved: %+v %v", out, err)
		}
		if n := countRows(t, admin, "ai_runtime_terminal_events", s.Identity); n != 2 {
			t.Fatalf("cleanup_update events = %d", n)
		}
	})
}

func TestTerminalStaleGenerationUnknownSessionAndRedeliveryAfterRestart(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		stale := s.Identity
		stale.Generation = "older-generation"
		if _, err := repo.RecordTerminal(ctx, terminalRecord(stale, nil)); !errors.Is(err, domain.ErrTerminalStaleGeneration) {
			t.Fatalf("stale generation: %v", err)
		}
		wrongRuntime := s.Identity
		wrongRuntime.RuntimeSessionID = "rt-other"
		if _, err := repo.RecordTerminal(ctx, terminalRecord(wrongRuntime, nil)); !errors.Is(err, domain.ErrTerminalUnknownSession) {
			t.Fatalf("a runtime session id with no mapping: %v", err)
		}
		if n := countRows(t, admin, "ai_runtime_terminal_outcomes", s.Identity); n != 0 {
			t.Fatalf("a stale record must not be stored: %d", n)
		}
		unknown := s.Identity
		unknown.BusinessSessionID = uuid.NewString()
		if _, err := repo.RecordTerminal(ctx, terminalRecord(unknown, nil)); !errors.Is(err, domain.ErrTerminalBindingMismatch) {
			t.Fatalf("a claimed session that differs from the mapping: %v", err)
		}
		rec := terminalRecord(s.Identity, nil)
		if _, err := repo.RecordTerminal(ctx, rec); err != nil {
			t.Fatal(err)
		}
		// The mapping moves on to a newer generation; the stored record's
		// redelivery is still an idempotent success and the newer one is unaffected.
		if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = jsonb_set(metadata, '{execution_generation}', '"newer"') WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
			t.Fatal(err)
		}
		if out, err := repo.RecordTerminal(ctx, rec); err != nil || out.Status != "replayed" {
			t.Fatalf("redelivery after the mapping moved: %+v %v", out, err)
		}
		if _, err := repo.RecordTerminal(ctx, failedRecord(s.Identity, executioncontract.FailureRuntimeError)); err == nil {
			t.Fatal("old generation must not write a failure for the superseded execution")
		}
		if _, err := repo.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, "newer"); !errors.Is(err, domain.ErrTerminalNotFound) {
			t.Fatalf("the newer generation must be unaffected: %v", err)
		}
	})
}

func TestTerminalConcurrentDeliveriesYieldExactlyOneRecord(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, _ *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		s := seedTerminalSession(t, admin)
		same := terminalRecord(s.Identity, nil)
		var wg sync.WaitGroup
		results := make(chan string, 16)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out, err := repo.RecordTerminal(ctx, same)
				if err != nil {
					results <- "error:" + err.Error()
					return
				}
				results <- out.Status
			}()
		}
		wg.Wait()
		close(results)
		created := 0
		for r := range results {
			switch r {
			case "created":
				created++
			case "replayed":
			default:
				t.Fatalf("unexpected result %s", r)
			}
		}
		if created != 1 {
			t.Fatalf("created = %d, want exactly 1", created)
		}

		// Two different terminals race: exactly one is durable, the other is refused.
		race := seedTerminalSession(t, admin)
		candidates := []executioncontract.TerminalRecord{
			terminalRecord(race.Identity, nil),
			failedRecord(race.Identity, executioncontract.FailureMediaFailed),
			terminalRecord(race.Identity, func(r *executioncontract.TerminalRecord) { r.ReasonCode = executioncontract.ReasonMerchantEmergencyEnd }),
		}
		outcomes := make(chan error, len(candidates))
		for _, c := range candidates {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := repo.RecordTerminal(ctx, c)
				outcomes <- err
			}()
		}
		wg.Wait()
		close(outcomes)
		won := 0
		for err := range outcomes {
			var rej *domain.TerminalRejection
			switch {
			case err == nil:
				won++
			case !errors.As(err, &rej):
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if won != 1 || countRows(t, admin, "ai_runtime_terminal_outcomes", race.Identity) != 1 {
			t.Fatalf("winners = %d", won)
		}
	})
}

func TestTerminalRecordNeverHoldsTwoPoolConnections(t *testing.T) {
	admin := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 2)
	s := seedTerminalSession(t, admin)
	one := terminalPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL", 1)
	repo := NewPostgresTerminalOutcomeRepository(one)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec := terminalRecord(s.Identity, nil)
	for _, call := range []func() error{
		func() error { _, err := repo.RecordTerminal(ctx, rec); return err },
		func() error { _, err := repo.RecordTerminal(ctx, rec); return err },
		func() error {
			_, err := repo.GetTerminal(ctx, s.TenantID, s.BusinessSessionID, s.Generation)
			return err
		},
		func() error { _, err := repo.LatestTerminal(ctx, s.TenantID, s.BusinessSessionID); return err },
		func() error {
			_, err := repo.RecordTerminal(ctx, failedRecord(s.Identity, executioncontract.FailureMediaFailed))
			var rej *domain.TerminalRejection
			if errors.As(err, &rej) {
				return nil
			}
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatalf("a single-connection pool must be enough: %v", err)
		}
	}
}

func TestTerminalTablesAreTenantIsolatedAndImmutableForNonSuperusers(t *testing.T) {
	forEachTerminalRole(t, func(t *testing.T, admin, app *pgxpool.Pool, repo domain.TerminalOutcomeRepository) {
		ctx := context.Background()
		a, b := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
		for _, s := range []terminalFixtureSession{a, b} {
			if _, err := repo.RecordTerminal(ctx, terminalRecord(s.Identity, nil)); err != nil {
				t.Fatal(err)
			}
		}
		var rej *domain.TerminalRejection
		if _, err := repo.RecordTerminal(ctx, failedRecord(a.Identity, executioncontract.FailureMediaFailed)); !errors.As(err, &rej) {
			t.Fatalf("expected an audited late failure: %v", err)
		}
		// The reader is tenant scoped: tenant B cannot read tenant A's record.
		if _, err := repo.GetTerminal(ctx, b.TenantID, a.BusinessSessionID, a.Generation); !errors.Is(err, domain.ErrTerminalNotFound) {
			t.Fatalf("cross-tenant read: %v", err)
		}
		// A record claiming tenant A for tenant B's session cannot be stored.
		forged := a.Identity
		forged.BusinessSessionID = b.BusinessSessionID
		if _, err := repo.RecordTerminal(ctx, failedRecord(forged, executioncontract.FailureRuntimeError)); err == nil {
			t.Fatal("cross-tenant session accepted")
		}

		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		count := func(table string) int {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		// With no tenant bound, nothing is visible even to the owner (FORCE RLS).
		if n := count("ai_runtime_terminal_outcomes"); n != 0 {
			t.Fatalf("no tenant set: %d rows visible", n)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, a.TenantID); err != nil {
			t.Fatal(err)
		}
		var foreign int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ai_runtime_terminal_outcomes WHERE tenant_id <> $1`, a.TenantID).Scan(&foreign); err != nil || foreign != 0 {
			t.Fatalf("tenant A sees %d foreign rows (%v)", foreign, err)
		}
		if n := count("ai_runtime_terminal_outcomes"); n != 1 {
			t.Fatalf("tenant A sees %d rows", n)
		}
		// WITH CHECK: another tenant's id cannot be inserted under tenant A.
		sp1 := "SAVEPOINT s1"
		mustFail := func(label, sql string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, sp1); err != nil {
				t.Fatal(err)
			}
			// Denied means an error, or a policy that leaves no row to change.
			if tag, err := tx.Exec(ctx, sql, args...); err == nil && tag.RowsAffected() != 0 {
				t.Fatalf("%s was allowed", label)
			}
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT s1"); err != nil {
				t.Fatal(err)
			}
		}
		mustFail("insert for another tenant", `INSERT INTO ai_runtime_terminal_events
			(tenant_id, stream_session_id, generation, terminal_record_id, kind, dedupe_key, incoming_record_hash, payload)
			VALUES ($1, $2, 'g', 'tr:'||repeat('0', 64), 'late_success', 'x', repeat('0', 64), '{}'::jsonb)`, b.TenantID, b.BusinessSessionID)
		mustFail("core rewrite (FAILED/ENDED flip)", `UPDATE ai_runtime_terminal_outcomes SET terminal_phase = 'failed', reason_code = 'execution_failed', business_outcome = 'FAILED', failure_class = 'runtime_error'`)
		mustFail("hash rewrite", `UPDATE ai_runtime_terminal_outcomes SET record_hash = repeat('f', 64)`)
		mustFail("cleanup attempts decrease", `UPDATE ai_runtime_terminal_outcomes SET cleanup_attempts = -1`)
		mustFail("event rewrite", `UPDATE ai_runtime_terminal_events SET kind = 'late_failure'`)
		// There is no DELETE policy: the statement deletes nothing.
		tag, err := tx.Exec(ctx, `DELETE FROM ai_runtime_terminal_outcomes`)
		if err == nil && tag.RowsAffected() != 0 {
			t.Fatalf("delete removed %d evidence rows", tag.RowsAffected())
		}
	})
}

func TestTerminalTablesEnableAndForceRowLevelSecurity(t *testing.T) {
	admin := terminalPool(t, "LIVENTO_019_TEST_DATABASE_URL", 1)
	for _, table := range []string{"ai_runtime_terminal_outcomes", "ai_runtime_terminal_events"} {
		var enabled, forced bool
		if err := admin.QueryRow(context.Background(), `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1`, table).Scan(&enabled, &forced); err != nil || !enabled || !forced {
			t.Fatalf("%s: enabled=%v forced=%v %v", table, enabled, forced, err)
		}
	}
	var definers int
	var name string
	if err := admin.QueryRow(context.Background(), `SELECT count(*), COALESCE(min(proname), '') FROM pg_proc WHERE prosecdef AND proname LIKE 'ai_runtime_terminal%'`).Scan(&definers, &name); err != nil || definers != 1 || name != "ai_runtime_terminal_bind" {
		t.Fatalf("exactly one SECURITY DEFINER function (the binding lookup) is expected: %d %s %v", definers, name, err)
	}
}
