package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-021 against a real PostgreSQL: the REAL session repository, the REAL command audit and the REAL
// RLS-protected terminal store, read through the merchant reader under a non-superuser, non-BYPASSRLS role.
func TestTerminalMerchantOutcomesPostgres(t *testing.T) {
	admin := supPGPool(t, "LIVENTO_019_TEST_DATABASE_URL")
	app := supPGPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL")
	var super, bypass bool
	if err := app.QueryRow(context.Background(), `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass); err != nil || super || bypass {
		t.Fatalf("app role must be unprivileged: %v %v %v", super, bypass, err)
	}
	ctx := context.Background()
	sessions := repository.NewPostgresAIRuntimeControlRepository(admin)
	terminals := repository.NewPostgresTerminalOutcomeRepository(app)
	reader := NewMerchantOutcomesReader(MerchantOutcomesDeps{Sessions: sessions, Terminals: terminals, Commands: sessions, Business: sessions})
	id := seedSupSession(t, admin)
	other := seedSupSession(t, admin) // another tenant

	out, err := reader.ReadOutcomes(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	if err != nil || out.Terminal.Availability != AvailNotRecorded || out.Identity != id || out.Execution.Availability != AvailUnsupported {
		t.Fatalf("before any record: %+v %v", out, err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if biz, _ := out.BusinessStatus.Data.(MerchantBusinessStatus); out.BusinessStatus.Availability != AvailAvailable || biz.Status != "live" {
		t.Fatalf("business status comes from the stream row: %+v", out.BusinessStatus)
	}
	// Host-config rotation: an archived config makes GetStreamBinding refuse the session, but the business
	// status must stay readable (it does not depend on startup eligibility).
	if _, err := admin.Exec(ctx, `UPDATE ai_host_configs SET status = 'archived' WHERE id = (SELECT ai_host_config_id FROM stream_sessions WHERE id = $1)`, id.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.GetStreamBinding(ctx, id.TenantID, id.BusinessSessionID); err == nil {
		t.Fatal("precondition: the binding read must reject an archived config, otherwise this test proves nothing")
	}
	if rotated, err := reader.ReadOutcomes(ctx, id.TenantID, id.BusinessSessionID, id.Generation); err != nil || rotated.BusinessStatus.Availability != AvailAvailable {
		t.Fatalf("archived config must not hide the business status: %+v %v", rotated, err)
	}
	rec := executioncontract.TerminalRecord{Identity: id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceMerchantCommand,
		CommandRef: &executioncontract.CommandRef{CommandID: "end-1", ActorID: "owner-1"}, TerminalSequence: 5, FirstAIBroadcast: true,
		TerminalAt: at, RecordedAt: at, Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := terminals.RecordTerminal(ctx, rec); err != nil {
		t.Fatal(err)
	}
	out, err = reader.ReadOutcomes(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	data, _ := out.Terminal.Data.(MerchantTerminal)
	if err != nil || out.Terminal.Availability != AvailAvailable || data.BusinessOutcome != executioncontract.OutcomeEnded || data.ReconciledAt != nil || data.Cleanup.Status != executioncontract.CleanupPending {
		t.Fatalf("after record: %+v %v", out, err)
	}
	var rows int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM ai_runtime_terminal_outcomes WHERE stream_session_id = $1`, id.BusinessSessionID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("reads must not write terminal rows: %d %v", rows, err)
	}
	var stale *MerchantOutcomesStaleError
	if _, err := reader.ReadOutcomes(ctx, id.TenantID, id.BusinessSessionID, "an-older-generation"); !errors.As(err, &stale) || stale.Current != id.Generation {
		t.Fatalf("stale generation: %v", err)
	}
	// Tenant isolation: another tenant can neither see this session nor its terminal.
	if _, err := reader.ReadOutcomes(ctx, other.TenantID, id.BusinessSessionID, id.Generation); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("foreign tenant must get the non-disclosing denial: %v", err)
	}
	if _, err := reader.ReadCommand(ctx, other.TenantID, id.BusinessSessionID, "end-1", id.Generation); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("foreign tenant command read: %v", err)
	}

	// A2: pending, applied and not_recorded, with no write and no replay mark from a GET.
	req := executioncontract.CommandRequest{Identity: id, CommandID: "hold-1", Command: executioncontract.Hold, ActorID: "owner-1", RequestedAt: at}
	if _, err := sessions.ClaimExecutionCommand(ctx, req); err != nil {
		t.Fatal(err)
	}
	snapshot := func() (n, replays int) {
		if err := admin.QueryRow(ctx, `SELECT count(*), coalesce(sum(replay_count), 0) FROM ai_runtime_execution_commands WHERE stream_session_id = $1`, id.BusinessSessionID).Scan(&n, &replays); err != nil {
			t.Fatal(err)
		}
		return
	}
	cmd, err := reader.ReadCommand(ctx, id.TenantID, id.BusinessSessionID, "hold-1", id.Generation)
	if err != nil || cmd.State != "pending" || cmd.Outcome != nil {
		t.Fatalf("pending: %+v %v", cmd, err)
	}
	if cmd, err = reader.ReadCommand(ctx, id.TenantID, id.BusinessSessionID, "unknown", id.Generation); err != nil || cmd.State != AvailNotRecorded {
		t.Fatalf("not recorded: %+v %v", cmd, err)
	}
	held := true
	if _, err := sessions.RecordExecutionCommandOutcome(ctx, executioncontract.CommandOutcome{CommandRequest: req, Status: "applied", ResultAt: at, Sequence: 6, Effect: executioncontract.RescueEffects[executioncontract.Hold], Held: &held}, false); err != nil {
		t.Fatal(err)
	}
	n0, r0 := snapshot()
	for i := 0; i < 3; i++ {
		if cmd, err = reader.ReadCommand(ctx, id.TenantID, id.BusinessSessionID, "hold-1", id.Generation); err != nil || cmd.State != "recorded" || cmd.Outcome.Status != "applied" || cmd.Outcome.Held == nil || !*cmd.Outcome.Held {
			t.Fatalf("applied: %+v %v", cmd, err)
		}
		if _, err = reader.ReadCommand(ctx, id.TenantID, id.BusinessSessionID, "never-claimed", id.Generation); err != nil {
			t.Fatal(err)
		}
	}
	if n1, r1 := snapshot(); n1 != n0 || r1 != r0 || n1 != 1 {
		t.Fatalf("GET must not create rows or replay marks: rows %d->%d replays %d->%d", n0, n1, r0, r1)
	}
	// A command id from another session is never found through this identity.
	if cmd, err = reader.ReadCommand(ctx, other.TenantID, other.BusinessSessionID, "hold-1", other.Generation); err != nil || cmd.State != AvailNotRecorded {
		t.Fatalf("command ids are identity-scoped: %+v %v", cmd, err)
	}
}
