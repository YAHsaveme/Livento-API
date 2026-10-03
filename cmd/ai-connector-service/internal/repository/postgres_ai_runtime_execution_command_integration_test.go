package repository

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-016 durable command record against a real, disposable PostgreSQL with
// the full migration chain applied. Set LIVENTO_016_TEST_DATABASE_URL to a
// loopback livento_016_test database.
func commandTestDB(t *testing.T) (*pgxpool.Pool, func(string, ...any)) {
	t.Helper()
	raw := os.Getenv("LIVENTO_016_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_016_TEST_DATABASE_URL for the P0-FB-016 command-record suite")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/livento_016_test" {
		t.Fatal("P0-FB-016 tests require the loopback livento_016_test database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db, func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

func seedCommandSession(t *testing.T, exec func(string, ...any)) executioncontract.Identity {
	t.Helper()
	tenant, owner, host, config, stream := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@016.test")
	exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, tenant, "t-"+tenant, owner)
	exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, host, tenant)
	exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, config, host, tenant)
	exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		VALUES ($1, $2, $3, $4, '016', 'account-1', 'live', now(), now() + interval '2 hours', 'merchant_preparation_required')`, stream, tenant, host, config)
	return executioncontract.Identity{TenantID: tenant, BusinessSessionID: stream, RuntimeSessionID: "rt-" + stream, Generation: uuid.NewString()}
}

func TestExecutionCommandRecordClaimRecordOnceReplayAndTerminal(t *testing.T) {
	db, exec := commandTestDB(t)
	repo := NewPostgresAIRuntimeControlRepository(db)
	ctx := context.Background()
	id := seedCommandSession(t, exec)
	req := executioncontract.CommandRequest{Identity: id, CommandID: "end-1", Command: executioncontract.End, ActorID: "owner-1",
		RequestedAt: time.Date(2026, 9, 30, 0, 0, 0, 123456000, time.UTC)}

	first, err := repo.ClaimExecutionCommand(ctx, req)
	if err != nil || first.Outcome != nil || first.Request != req {
		t.Fatalf("claim: %+v %v", first, err)
	}
	again, err := repo.ClaimExecutionCommand(ctx, req)
	if err != nil || !again.SameIntent(req) || again.Outcome != nil {
		t.Fatalf("second claim is the same pending row: %+v %v", again, err)
	}
	other := req
	other.Command = executioncontract.EmergencyEnd
	if conflict, err := repo.ClaimExecutionCommand(ctx, other); err != nil || conflict.SameIntent(other) {
		t.Fatalf("different intent must return the original binding: %+v %v", conflict, err)
	}
	if terminal, err := repo.FindAppliedTerminalCommand(ctx, id); err != nil || terminal != nil {
		t.Fatalf("pending is not applied: %+v %v", terminal, err)
	}

	held := false
	applied := executioncontract.CommandOutcome{CommandRequest: req, Status: "applied", ReasonCode: executioncontract.ReasonAppliedCommand,
		ResultAt: time.Now().UTC().Truncate(time.Microsecond), Sequence: 7, Effect: "closing_started", Held: &held}
	recorded, err := repo.RecordExecutionCommandOutcome(ctx, applied, false)
	if err != nil || recorded.Outcome == nil || recorded.Outcome.Effect != "closing_started" || recorded.Outcome.Sequence != 7 {
		t.Fatalf("record: %+v %v", recorded, err)
	}
	overwrite := applied
	overwrite.Status, overwrite.Effect, overwrite.ReasonCode = "rejected", "", executioncontract.ReasonInvalidLifecycleState
	kept, err := repo.RecordExecutionCommandOutcome(ctx, overwrite, true)
	if err != nil || kept.Outcome.Status != "applied" || kept.RuntimeReplayed {
		t.Fatalf("recorded outcome must be immutable: %+v %v", kept, err)
	}
	if err := repo.MarkExecutionCommandReplayed(ctx, id, req.CommandID); err != nil {
		t.Fatal(err)
	}
	replayed, _ := repo.ClaimExecutionCommand(ctx, req)
	if replayed.ReplayCount != 1 {
		t.Fatalf("replay count: %d", replayed.ReplayCount)
	}
	terminal, err := repo.FindAppliedTerminalCommand(ctx, id)
	if err != nil || terminal == nil || terminal.Request.CommandID != "end-1" {
		t.Fatalf("applied end not found: %+v %v", terminal, err)
	}
	stale := id
	stale.Generation = "other-generation"
	if terminal, _ := repo.FindAppliedTerminalCommand(ctx, stale); terminal != nil {
		t.Fatal("applied end leaked across generations")
	}
}

func TestExecutionCommandRecordIsTenantScopedAndConstrained(t *testing.T) {
	db, exec := commandTestDB(t)
	repo := NewPostgresAIRuntimeControlRepository(db)
	ctx := context.Background()
	a, b := seedCommandSession(t, exec), seedCommandSession(t, exec)
	req := executioncontract.CommandRequest{Identity: a, CommandID: "hold-1", Command: executioncontract.Hold, ActorID: "owner-1", RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if _, err := repo.ClaimExecutionCommand(ctx, req); err != nil {
		t.Fatal(err)
	}
	// Same command_id in another tenant is a different record.
	cross := req
	cross.Identity = b
	record, err := repo.ClaimExecutionCommand(ctx, cross)
	if err != nil || record.Request.TenantID != b.TenantID {
		t.Fatalf("tenant isolation: %+v %v", record, err)
	}
	// A session of tenant A cannot be recorded under tenant B (composite FK).
	forged := req
	forged.TenantID = b.TenantID
	if _, err := repo.ClaimExecutionCommand(ctx, forged); err == nil {
		t.Fatal("cross-tenant session accepted")
	}
	bad := req
	bad.CommandID, bad.Command = "start-1", executioncontract.Start
	if _, err := repo.ClaimExecutionCommand(ctx, bad); err == nil {
		t.Fatal("non-rescue command accepted by the record")
	}
	if _, err := db.Exec(ctx, `UPDATE ai_runtime_execution_commands SET status = 'applied', outcome = '{}'::jsonb WHERE tenant_id = $1`, a.TenantID); err == nil {
		t.Fatal("applied without effect accepted")
	}
	var rls bool
	if err := db.QueryRow(ctx, `SELECT relrowsecurity FROM pg_class WHERE relname = 'ai_runtime_execution_commands'`).Scan(&rls); err != nil || !rls {
		t.Fatalf("row level security: %v %v", rls, err)
	}
}

func TestListActiveRuntimeSessionsAfterPagesEveryActiveSession(t *testing.T) {
	db, exec := commandTestDB(t)
	repo := NewPostgresAIRuntimeControlRepository(db)
	ctx := context.Background()
	want := map[string]bool{}
	for range 5 {
		id := seedCommandSession(t, exec)
		var host, config string
		if err := db.QueryRow(ctx, `SELECT ai_host_id::text, ai_host_config_id::text FROM stream_sessions WHERE id = $1`, id.BusinessSessionID).Scan(&host, &config); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO ai_runtime_sessions (tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
			VALUES ($1, $2, $3, $4, $5, $6, repeat('a', 64), 'active', '{}'::jsonb)`, id.TenantID, id.BusinessSessionID, host, config, id.RuntimeSessionID, "k-"+id.BusinessSessionID)
		want[id.RuntimeSessionID] = true
	}
	seen, after := map[string]bool{}, ""
	for {
		page, err := repo.ListActiveRuntimeSessionsAfter(ctx, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, s := range page {
			if seen[s.ID] {
				t.Fatalf("session %s listed twice", s.ID)
			}
			seen[s.ID] = true
			if want[s.RuntimeSessionID] {
				delete(want, s.RuntimeSessionID)
			}
			after = s.ID
		}
	}
	if len(want) != 0 {
		t.Fatalf("pages missed sessions: %v", want)
	}
}
