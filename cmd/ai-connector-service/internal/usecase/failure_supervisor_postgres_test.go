package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-020 end to end against a real PostgreSQL: the REAL runtime-session repository (durable
// supervisor state in the JSONB metadata) and the REAL terminal store (precedence, RLS, write-once
// reconciliation). Only the Runtime, the stream-service callback and the Runtime stop are doubles.
// It runs on the same LIVENTO_019_TEST_* databases as the terminal suite.

func supPGPool(t *testing.T, key string) *pgxpool.Pool {
	t.Helper()
	raw := os.Getenv(key)
	if raw == "" {
		t.Skipf("set %s for the P0-FB-020 supervisor Postgres suite", key)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || !strings.HasPrefix(parsed.Path, "/livento_019_") {
		t.Fatalf("%s must point at a loopback livento_019_* database", key)
	}
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 6
	db, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func seedSupSession(t *testing.T, admin *pgxpool.Pool) executioncontract.Identity {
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
	exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@020.test")
	exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, owner)
	exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
	exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, '020', 'account-1', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, stream, tenant, host, config)
	exec(`INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
		VALUES ($1, $2, $3, $4, $5, $7, repeat('a', 64), 'active', jsonb_build_object('execution_contract', 'p0.execution.v1', 'execution_generation', $6::text))`,
		tenant, stream, host, config, runtime, generation, "k-"+stream)
	return executioncontract.Identity{TenantID: tenant, BusinessSessionID: stream, RuntimeSessionID: runtime, Generation: generation}
}

// pgFence stops through the real compare-and-swap, like the control usecase's Stop.
type pgFence struct {
	repo    domain.AIRuntimeSessionRepository
	ends    int
	stopErr error
}

func (f *pgFence) RequestSupervisorEnd(context.Context, string, string, string) (executioncontract.CommandOutcome, bool, error) {
	f.ends++
	return executioncontract.CommandOutcome{Status: "applied"}, false, nil
}

func (f *pgFence) Stop(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	if _, err := f.repo.MarkRuntimeSessionStatus(ctx, tenantID, streamSessionID, domain.AIRuntimeSessionStatusStopping, "", time.Now()); err != nil {
		return nil, err
	}
	return f.repo.MarkRuntimeSessionStatus(ctx, tenantID, streamSessionID, domain.AIRuntimeSessionStatusStopped, "", time.Now())
}

type pgRig struct {
	admin    *pgxpool.Pool
	sessions domain.AIRuntimeSessionRepository
	repo     SupervisorSessions
	terms    SupervisorTerminals
	fence    *pgFence
	notifier *supNotifier
	clock    *supClock
	id       executioncontract.Identity
	exec     *supExecution
	cfg      FailureSupervisorConfig
}

func newPGRig(t *testing.T) *pgRig {
	t.Helper()
	admin := supPGPool(t, "LIVENTO_019_TEST_DATABASE_URL")
	owner := supPGPool(t, "LIVENTO_019_TEST_OWNER_DATABASE_URL")
	app := supPGPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL")
	repo := repository.NewPostgresAIRuntimeControlRepository(owner)
	terms, ok := repository.NewPostgresTerminalOutcomeRepository(app).(SupervisorTerminals)
	if !ok {
		t.Fatal("the Postgres terminal repository must satisfy SupervisorTerminals")
	}
	sessions, ok := any(repo).(SupervisorSessions)
	if !ok {
		t.Fatal("the Postgres runtime-session repository must satisfy SupervisorSessions")
	}
	r := &pgRig{admin: admin, sessions: repo, repo: sessions, terms: terms, notifier: &supNotifier{}, clock: &supClock{t: time.Now().UTC()},
		id: seedSupSession(t, admin), exec: &supExecution{}}
	r.fence = &pgFence{repo: repo}
	r.exec.read = func(context.Context, string, string) (executioncontract.State, error) {
		return executioncontract.State{}, fmt.Errorf("%w: connection refused", domain.ErrAIRuntimeUnavailable)
	}
	r.cfg = FailureSupervisorConfig{RuntimeLostGrace: 90 * time.Second, BackoffBase: time.Second, BackoffCap: time.Second, FenceMaxAttempts: 3, NotifyMaxAttempts: 3}
	return r
}

func (r *pgRig) supervisor(t *testing.T) *FailureSupervisor {
	t.Helper()
	sup, err := NewFailureSupervisor(r.cfg, FailureSupervisorDeps{Sessions: r.repo, Execution: r.exec, Fence: r.fence, Terminals: r.terms,
		Notifier: r.notifier, Clock: r.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	return sup
}

// scanOnly scans only this rig's session: the shared test database holds other sessions.
func (r *pgRig) scanOnly(t *testing.T, sup *FailureSupervisor) {
	t.Helper()
	sessions, err := r.repo.ListActiveRuntimeSessionsAfter(context.Background(), "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.StreamSessionID == r.id.BusinessSessionID {
			sup.checkSession(context.Background(), s)
		}
	}
}

func (r *pgRig) row(t *testing.T) (status, lastError string) {
	t.Helper()
	if err := r.admin.QueryRow(context.Background(), `SELECT status, COALESCE(last_error, '') FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`,
		r.id.TenantID, r.id.BusinessSessionID).Scan(&status, &lastError); err != nil {
		t.Fatal(err)
	}
	return status, lastError
}

func TestFailureSupervisorPostgresRuntimeLostEndToEndAndRestartSafe(t *testing.T) {
	r := newPGRig(t)
	ctx := context.Background()
	sup := r.supervisor(t)
	r.scanOnly(t, sup)
	r.clock.advance(100 * time.Second)

	r.notifier.err = errors.New("stream-service down") // crash point: after record, before notify
	r.scanOnly(t, sup)
	rec, err := r.terms.GetTerminal(ctx, r.id.TenantID, r.id.BusinessSessionID, r.id.Generation)
	if err != nil {
		t.Fatalf("the failed record must be durable before the business callback: %v", err)
	}
	if rec.Source != executioncontract.SourceAPISupervisor || rec.TerminalPhase != executioncontract.Failed || *rec.FailureClass != executioncontract.FailureRuntimeLost ||
		rec.BusinessOutcome != executioncontract.OutcomeFailed || rec.ReconciledAt != nil {
		t.Fatalf("record = %+v", rec)
	}
	if status, _ := r.row(t); status != domain.AIRuntimeSessionStatusActive {
		t.Fatalf("the row must stay active until every step is done, got %s", status)
	}
	var terminalPhase, terminalGen string
	if err := r.admin.QueryRow(ctx, `SELECT COALESCE(metadata->>'execution_terminal_phase',''), COALESCE(metadata->>'execution_terminal_generation','') FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`,
		r.id.TenantID, r.id.BusinessSessionID).Scan(&terminalPhase, &terminalGen); err != nil {
		t.Fatal(err)
	}
	if terminalPhase != "failed" || terminalGen != r.id.Generation {
		t.Fatalf("API-held terminal evidence = %q %q", terminalPhase, terminalGen)
	}

	// the API restarts: a brand-new supervisor over the same database resumes where it stopped
	r.notifier.err = nil
	restarted := r.supervisor(t)
	r.clock.advance(10 * time.Second)
	r.scanOnly(t, restarted)
	status, _ := r.row(t)
	if status != domain.AIRuntimeSessionStatusStopped {
		t.Fatalf("the resumed supervisor must retire the row, status=%s", status)
	}
	rec, _ = r.terms.GetTerminal(ctx, r.id.TenantID, r.id.BusinessSessionID, r.id.Generation)
	if rec.ReconciledAt == nil {
		t.Fatal("reconciled_at must be set once the business callback succeeded")
	}
	var rows int
	_ = r.admin.QueryRow(ctx, `SELECT count(*) FROM ai_runtime_terminal_outcomes WHERE tenant_id = $1 AND stream_session_id = $2`, r.id.TenantID, r.id.BusinessSessionID).Scan(&rows)
	if rows != 1 {
		t.Fatalf("exactly one terminal row per generation, got %d", rows)
	}
	if r.notifier.n() != 2 || r.fence.ends != 0 {
		t.Fatalf("notify=%d ends=%d", r.notifier.n(), r.fence.ends)
	}
	// a late Runtime success after the supervisor FAILED is audited and rejected
	late := executioncontract.TerminalRecord{Identity: r.id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceRuntime, TerminalAt: time.Now().UTC(), RecordedAt: time.Now().UTC(),
		Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	_, err = r.terms.RecordTerminal(ctx, late)
	var rej *domain.TerminalRejection
	if !errors.As(err, &rej) || rej.Audit != executioncontract.AuditLateSuccess {
		t.Fatalf("late success must be rejected as late evidence: %v", err)
	}
}

func TestFailureSupervisorPostgresExistingEndedIsAdoptedAndFencingAbandonedLoudly(t *testing.T) {
	r := newPGRig(t)
	ctx := context.Background()
	ended := executioncontract.TerminalRecord{Identity: r.id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceRuntime, TerminalAt: time.Now().UTC(), RecordedAt: time.Now().UTC(),
		Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := r.terms.RecordTerminal(ctx, ended); err != nil {
		t.Fatal(err)
	}
	sup := r.supervisor(t)
	r.scanOnly(t, sup)
	r.clock.advance(100 * time.Second)
	r.scanOnly(t, sup)
	rec, _ := r.terms.GetTerminal(ctx, r.id.TenantID, r.id.BusinessSessionID, r.id.Generation)
	if rec.BusinessOutcome != executioncontract.OutcomeEnded || rec.Source != executioncontract.SourceRuntime {
		t.Fatalf("ENDED must stay ENDED: %+v", rec)
	}
	if r.notifier.n() != 0 {
		t.Fatal("no business failure may be sent for an ended execution")
	}

	// an unreachable Runtime that can never be stopped: the row is retired as lost, loudly
	l := newPGRig(t)
	l.fence.stopErr = fmt.Errorf("%w: refused", domain.ErrAIRuntimeUnavailable)
	lsup := l.supervisor(t)
	l.scanOnly(t, lsup)
	l.clock.advance(100 * time.Second)
	for range 5 {
		l.scanOnly(t, lsup)
		l.clock.advance(5 * time.Second)
	}
	status, lastError := l.row(t)
	if status != domain.AIRuntimeSessionStatusFailed || lastError != "runtime_lost" {
		t.Fatalf("lost row = %s %q", status, lastError)
	}
	if lsup.Health().FenceAbandoned != 1 {
		t.Fatalf("health = %+v", lsup.Health())
	}
}
