package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/pkg/executioncontract"
)

// stream-service stand-in that writes the stream_sessions row the way ConvergeTerminal does (the real
// usecase is covered in the stream-service module); everything on the ai-connector side is real.
type pgStreamService struct {
	mu    sync.Mutex
	admin *pgxpool.Pool
	err   error
	calls int
}

func (s *pgStreamService) ConvergeTerminal(ctx context.Context, req StreamTerminalNotification) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return s.err
	}
	want := strings.ToLower(string(req.BusinessOutcome))
	tag, err := s.admin.Exec(ctx, `UPDATE stream_sessions SET status = $3 WHERE tenant_id = $1 AND id = $2 AND status IN ('live', 'paused', 'ending', 'preparing', 'ready')`,
		req.TenantID, req.StreamSessionID, want)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: HTTP 409", ErrStreamCallbackRejected)
	}
	return nil
}

// P0-FB-019 step 3 against real PostgreSQL: the real terminal store (RLS, non-superuser app role), the
// real business status read and the real 021 outcomes facade. A crash between the terminal persist and the
// business update converges on redelivery or scan; reconciled_at is truthful at every step.
func TestTerminalBusinessConvergencePostgres(t *testing.T) {
	admin := supPGPool(t, "LIVENTO_019_TEST_DATABASE_URL")
	app := supPGPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL")
	ctx := context.Background()
	sessions := repository.NewPostgresAIRuntimeControlRepository(admin)
	terminals := repository.NewPostgresTerminalOutcomeRepository(app).(SupervisorTerminals)
	reader := NewMerchantOutcomesReader(MerchantOutcomesDeps{Sessions: sessions, Terminals: terminals, Business: sessions})
	stream := &pgStreamService{admin: admin}
	converger, err := NewTerminalConverger(stream, sessions, sessions, terminals, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	seed := func(business string, outcome executioncontract.BusinessOutcome, reason executioncontract.ReasonCode) executioncontract.Identity {
		id := seedSupSession(t, admin)
		if _, err := admin.Exec(ctx, `UPDATE stream_sessions SET status = $2 WHERE id = $1`, id.BusinessSessionID, business); err != nil {
			t.Fatal(err)
		}
		rec := executioncontract.TerminalRecord{Identity: id, TerminalPhase: executioncontract.Ended, ReasonCode: reason, BusinessOutcome: outcome,
			Source: executioncontract.SourceRuntime, TerminalAt: at, RecordedAt: at, Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}
		if outcome == executioncontract.OutcomeFailed {
			class := executioncontract.FailureRuntimeLost
			rec.TerminalPhase, rec.FailureClass = executioncontract.Failed, &class
		}
		if _, err := terminals.RecordTerminal(ctx, rec.Seal()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	outcomes := func(id executioncontract.Identity) (business string, reconciled *time.Time) {
		t.Helper()
		out, err := reader.ReadOutcomes(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
		if err != nil {
			t.Fatal(err)
		}
		business = out.BusinessStatus.Data.(MerchantBusinessStatus).Status
		return business, out.Terminal.Data.(MerchantTerminal).ReconciledAt
	}

	t.Run("emergency end converges to ENDED and the facade shows it", func(t *testing.T) {
		id := seed("ending", executioncontract.OutcomeEnded, executioncontract.ReasonMerchantEmergencyEnd)
		if status, reconciled := outcomes(id); status != "ending" || reconciled != nil {
			t.Fatalf("before: %s %v", status, reconciled)
		}
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, id); err != nil || got != ConvergenceDone {
			t.Fatalf("converge: %s %v", got, err)
		}
		status, first := outcomes(id)
		if status != "ended" || first == nil {
			t.Fatalf("after: %s %v", status, first)
		}
		// Replay: idempotent, the first reconciled_at wins, stream-service is not called again.
		calls := stream.calls
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, id); err != nil || got != ConvergenceAlready || stream.calls != calls {
			t.Fatalf("replay: %s %v calls %d->%d", got, err, calls, stream.calls)
		}
		if _, second := outcomes(id); second == nil || !second.Equal(*first) {
			t.Fatalf("reconciled_at changed: %v -> %v", first, second)
		}
	})

	t.Run("crash after the terminal persist converges after the outage", func(t *testing.T) {
		id := seed("live", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd)
		stream.mu.Lock()
		stream.err = errors.New("stream-service is down")
		stream.mu.Unlock()
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, id); err == nil || got != ConvergencePending {
			t.Fatalf("outage: %s %v", got, err)
		}
		if status, reconciled := outcomes(id); status != "live" || reconciled != nil {
			t.Fatalf("an outage must leave the business row and reconciled_at alone: %s %v", status, reconciled)
		}
		stream.mu.Lock()
		stream.err = nil
		stream.mu.Unlock()
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, id); err != nil || got != ConvergenceDone {
			t.Fatalf("recovery: %s %v", got, err)
		}
		if status, reconciled := outcomes(id); status != "ended" || reconciled == nil {
			t.Fatalf("after recovery: %s %v", status, reconciled)
		}
	})

	t.Run("a success callback that changed nothing is not reconciliation", func(t *testing.T) {
		id := seed("live", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd)
		silent := &noopStreamService{}
		c, _ := NewTerminalConverger(silent, sessions, sessions, terminals, nil)
		if got, err := c.ConvergeIfRecorded(ctx, terminals, id); err != nil || got != ConvergencePending {
			t.Fatalf("%s %v", got, err)
		}
		if status, reconciled := outcomes(id); status != "live" || reconciled != nil {
			t.Fatalf("%s %v", status, reconciled)
		}
	})

	t.Run("FAILED business row is never erased by a late success", func(t *testing.T) {
		id := seed("failed", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd)
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, id); err != nil || got != ConvergenceDiverged {
			t.Fatalf("%s %v", got, err)
		}
		if status, reconciled := outcomes(id); status != "failed" || reconciled != nil {
			t.Fatalf("%s %v", status, reconciled)
		}
	})

	t.Run("genuine failure converges to FAILED and ENDED is not rewritten by a late failure", func(t *testing.T) {
		failed := seed("live", executioncontract.OutcomeFailed, executioncontract.ReasonExecutionFailed)
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, failed); err != nil || got != ConvergenceDone {
			t.Fatalf("%s %v", got, err)
		}
		if status, reconciled := outcomes(failed); status != "failed" || reconciled == nil {
			t.Fatalf("%s %v", status, reconciled)
		}
		ended := seed("ended", executioncontract.OutcomeFailed, executioncontract.ReasonExecutionFailed)
		if got, err := converger.ConvergeIfRecorded(ctx, terminals, ended); err != nil || got != ConvergenceDiverged {
			t.Fatalf("%s %v", got, err)
		}
		if status, reconciled := outcomes(ended); status != "ended" || reconciled != nil {
			t.Fatalf("%s %v", status, reconciled)
		}
	})
}

func TestTerminalConvergenceStaleGenerationPostgres(t *testing.T) {
	admin := supPGPool(t, "LIVENTO_019_TEST_DATABASE_URL")
	app := supPGPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL")
	ctx := context.Background()
	sessions := repository.NewPostgresAIRuntimeControlRepository(admin)
	terminals := repository.NewPostgresTerminalOutcomeRepository(app).(SupervisorTerminals)
	stream := &pgStreamService{admin: admin}
	converger, err := NewTerminalConverger(stream, sessions, sessions, terminals, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := seedSupSession(t, admin)
	at := time.Now().UTC().Truncate(time.Microsecond)
	rec := executioncontract.TerminalRecord{Identity: id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceRuntime, TerminalAt: at, RecordedAt: at,
		Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := terminals.RecordTerminal(ctx, rec); err != nil {
		t.Fatal(err)
	}
	// G1 is stored unreconciled; the mapping advances to G2 and the business row ends.
	if _, err := admin.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = jsonb_set(metadata, '{execution_generation}', '"gen-2"') WHERE stream_session_id = $1`, id.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `UPDATE stream_sessions SET status = 'ended' WHERE id = $1`, id.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	stored, err := terminals.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := converger.Converge(ctx, *stored); err != nil || got != ConvergenceStale || stream.calls != 0 {
		t.Fatalf("%s %v callbacks=%d", got, err, stream.calls)
	}
	if again, _ := terminals.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation); again.ReconciledAt != nil {
		t.Fatal("a stale generation must not be stamped from the newer execution status")
	}
}

type noopStreamService struct{}

func (noopStreamService) ConvergeTerminal(context.Context, StreamTerminalNotification) error {
	return nil
}

// advancingStore moves the mapping to another generation exactly between the converger's last read and the
// stamp (deterministic barrier on the real store).
type advancingStore struct {
	SupervisorTerminals
	admin *pgxpool.Pool
}

func (s advancingStore) MarkTerminalReconciled(ctx context.Context, tenantID, sessionID, generation string, at time.Time) error {
	if _, err := s.admin.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = jsonb_set(metadata, '{execution_generation}', '"gen-2"') WHERE stream_session_id = $1`, sessionID); err != nil {
		return err
	}
	return s.SupervisorTerminals.MarkTerminalReconciled(ctx, tenantID, sessionID, generation, at)
}

func TestTerminalStampIsFencedByTheMappingInItsOwnTransactionPostgres(t *testing.T) {
	admin := supPGPool(t, "LIVENTO_019_TEST_DATABASE_URL")
	app := supPGPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL")
	ctx := context.Background()
	sessions := repository.NewPostgresAIRuntimeControlRepository(admin)
	terminals := repository.NewPostgresTerminalOutcomeRepository(app).(SupervisorTerminals)
	id := seedSupSession(t, admin)
	at := time.Now().UTC().Truncate(time.Microsecond)
	rec := executioncontract.TerminalRecord{Identity: id, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceRuntime, TerminalAt: at, RecordedAt: at,
		Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}.Seal()
	if _, err := terminals.RecordTerminal(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `UPDATE stream_sessions SET status = 'ending' WHERE id = $1`, id.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	c, err := NewTerminalConverger(&pgStreamService{admin: admin}, sessions, sessions, advancingStore{terminals, admin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := terminals.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	if got, err := c.Converge(ctx, *stored); err != nil || got != ConvergenceStale {
		t.Fatalf("%s %v", got, err)
	}
	if after, _ := terminals.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation); after.ReconciledAt != nil {
		t.Fatal("G1 was stamped although the mapping had advanced to G2 before the update")
	}
	// The store itself refuses directly, for any caller.
	if err := terminals.MarkTerminalReconciled(ctx, id.TenantID, id.BusinessSessionID, id.Generation, at); !errors.Is(err, domain.ErrTerminalStaleGeneration) {
		t.Fatalf("direct stamp of a non-current generation: %v", err)
	}
}
