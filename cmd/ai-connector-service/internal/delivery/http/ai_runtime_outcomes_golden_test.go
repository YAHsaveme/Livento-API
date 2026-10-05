package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/middleware"
)

// The fixtures in testdata/merchant_outcomes_v1 are the exact HTTP bodies of the REAL handler and reader
// (not hand-written). Regenerate with UPDATE_MERCHANT_OUTCOMES_FIXTURES=1 and review the diff: the Web
// consumer builds against these files.

var goldenID = executioncontract.Identity{
	TenantID: "11111111-1111-4111-8111-111111111111", BusinessSessionID: "22222222-2222-4222-8222-222222222222",
	RuntimeSessionID: "rt-0001", Generation: "3",
}

type goldenSessions struct{ status string }

func (g goldenSessions) GetRuntimeSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	return &domain.AIRuntimeSession{TenantID: goldenID.TenantID, StreamSessionID: goldenID.BusinessSessionID, RuntimeSessionID: goldenID.RuntimeSessionID, Status: g.status,
		Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": goldenID.Generation}}, nil
}

type goldenBindings struct {
	status string
	err    error
}

func (g goldenBindings) GetStreamBinding(context.Context, string, string) (*domain.AIRuntimeStreamBinding, error) {
	if g.err != nil {
		return nil, g.err
	}
	return &domain.AIRuntimeStreamBinding{TenantID: goldenID.TenantID, StreamSessionID: goldenID.BusinessSessionID, StreamStatus: g.status}, nil
}

type goldenTerminals struct {
	stored *domain.StoredTerminal
	err    error
}

func (g goldenTerminals) RecordTerminal(context.Context, executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
	panic("write")
}
func (g goldenTerminals) GetTerminal(context.Context, string, string, string) (*domain.StoredTerminal, error) {
	return g.stored, g.err
}
func (g goldenTerminals) LatestTerminal(context.Context, string, string) (*domain.StoredTerminal, error) {
	panic("latest")
}

type goldenCommands struct {
	record *domain.AIRuntimeExecutionCommandRecord
	err    error
}

func (g goldenCommands) ReadExecutionCommand(context.Context, executioncontract.Identity, string) (*domain.AIRuntimeExecutionCommandRecord, error) {
	return g.record, g.err
}

type goldenRuntime struct {
	state executioncontract.State
	err   error
}

func (g goldenRuntime) GetExecution(context.Context, string) (executioncontract.State, executioncontract.Capabilities, error) {
	return g.state, executioncontract.Capabilities{}, g.err
}
func (g goldenRuntime) RequestExecutionCommand(context.Context, string, executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	panic("command")
}

func goldenTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func tp(s string) *time.Time { t := goldenTime(s); return &t }

func goldenStored(mutate func(*executioncontract.TerminalRecord)) *domain.StoredTerminal {
	secret := "provider-ref-never-exposed"
	r := executioncontract.TerminalRecord{
		Identity: goldenID, TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd,
		BusinessOutcome: executioncontract.OutcomeEnded, Source: executioncontract.SourceMerchantCommand,
		CommandRef:       &executioncontract.CommandRef{CommandID: "cmd-end-1", ActorID: "actor-never-exposed"},
		TerminalSequence: 42, FirstAIBroadcast: true, FirstPlayableEvidenceID: &secret,
		StopRequestedAt: tp("2026-10-05T10:00:00Z"), ClosingStartedAt: tp("2026-10-05T10:00:02Z"), EndingStartedAt: tp("2026-10-05T10:00:05Z"),
		TerminalAt: goldenTime("2026-10-05T10:00:09Z"), RecordedAt: goldenTime("2026-10-05T10:00:10Z"),
		Cleanup:      executioncontract.Cleanup{Status: executioncontract.CleanupSucceeded, Attempts: 1, Refs: executioncontract.CleanupRefs{LiveKitRoom: &secret}},
		EvidenceRefs: executioncontract.EvidenceRefs{DiagnosticRef: &secret},
	}
	if mutate != nil {
		mutate(&r)
	}
	sealed := r.Seal()
	if err := executioncontract.ValidateTerminalRecord(sealed); err != nil {
		panic("golden terminal record must be a valid C-TERMINAL record: " + err.Error())
	}
	return &domain.StoredTerminal{TerminalRecord: sealed, ReceivedAt: goldenTime("2026-10-05T10:00:11Z"), ReconciledAt: tp("2026-10-05T10:00:12Z")}
}

func goldenServe(t *testing.T, reader usecase.MerchantOutcomesReader, path string) (int, []byte) {
	t.Helper()
	handler := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	if reader != nil {
		handler.SetMerchantOutcomes(reader)
	}
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}", func(r chi.Router) { handler.RegisterRoutes(r) })
	ctx := context.WithValue(context.WithValue(context.Background(), middleware.TenantRoleKey, "member"), middleware.UserIDKey, "u1")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/workspaces/"+goldenID.TenantID+"/sessions/"+goldenID.BusinessSessionID+path, nil).WithContext(ctx))
	return rec.Code, rec.Body.Bytes()
}

func goldenCompare(t *testing.T, name string, body []byte) {
	t.Helper()
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, bytes.TrimSpace(body), "", "  "); err != nil {
		t.Fatalf("%s is not JSON: %v: %s", name, err, body)
	}
	pretty.WriteByte('\n')
	path := filepath.Join("..", "..", "..", "..", "..", "testdata", "merchant_outcomes_v1", name+".json")
	if os.Getenv("UPDATE_MERCHANT_OUTCOMES_FIXTURES") == "1" {
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), pretty.Bytes()) {
		t.Fatalf("%s differs from the real handler output (UPDATE_MERCHANT_OUTCOMES_FIXTURES=1 to regenerate):\n%s", name, pretty.String())
	}
}

func TestMerchantOutcomesFixturesAreRealHandlerOutput(t *testing.T) {
	clock := func() time.Time { return goldenTime("2026-10-05T10:01:00Z") }
	business := goldenBindings{status: "live"} // terminal ENDED while the business row is still live: reconciliation lag
	readerB := func(biz goldenBindings, status string, term domain.TerminalOutcomeRepository, cmds domain.AIRuntimeExecutionCommandReader, rt usecase.RuntimeExecutionClient) usecase.MerchantOutcomesReader {
		return usecase.NewMerchantOutcomesReader(usecase.MerchantOutcomesDeps{Sessions: goldenSessions{status}, Bindings: biz, Terminals: term, Commands: cmds, Execution: rt, Clock: clock})
	}
	reader := func(status string, term domain.TerminalOutcomeRepository, cmds domain.AIRuntimeExecutionCommandReader, rt usecase.RuntimeExecutionClient) usecase.MerchantOutcomesReader {
		return readerB(business, status, term, cmds, rt)
	}
	notReconciled := goldenStored(nil)
	notReconciled.ReconciledAt = nil
	down := goldenRuntime{err: &usecase.AIRuntimeHTTPError{StatusCode: 502}}
	live := goldenRuntime{state: executioncontract.State{Identity: goldenID, Phase: executioncontract.Selling, Sequence: 30, RuntimeReady: true, FirstBroadcast: true,
		Hold: &executioncontract.HoldState{Held: true, HeldAt: tp("2026-10-05T09:59:00Z")}}}
	failedClass := executioncontract.FailureRuntimeLost
	outcomes := map[string]usecase.MerchantOutcomesReader{
		"terminal_ended": readerB(business, "stopped", goldenTerminals{stored: notReconciled}, nil, down),
		"terminal_failed": readerB(goldenBindings{status: "failed"}, "failed", goldenTerminals{stored: goldenStored(func(r *executioncontract.TerminalRecord) {
			r.TerminalPhase, r.ReasonCode, r.BusinessOutcome, r.FailureClass, r.Source, r.CommandRef = executioncontract.Failed, executioncontract.ReasonExecutionFailed,
				executioncontract.OutcomeFailed, &failedClass, executioncontract.SourceRuntime, nil
			r.Cleanup.Status, r.Cleanup.Attempts = executioncontract.CleanupRetrying, 3
		})}, nil, down),
		"terminal_canceled": readerB(goldenBindings{status: "canceled"}, "stopped", goldenTerminals{stored: goldenStored(func(r *executioncontract.TerminalRecord) {
			// A valid pre-live cancellation: stop requested, no closing/ending phase, no first broadcast or playable evidence.
			r.TerminalPhase, r.ReasonCode, r.BusinessOutcome, r.FirstAIBroadcast = executioncontract.Ended, executioncontract.ReasonPreLiveCancel, executioncontract.OutcomeCanceled, false
			r.FirstPlayableEvidenceID, r.ClosingStartedAt, r.EndingStartedAt = nil, nil, nil
		})}, nil, down),
		"terminal_not_recorded": reader("active", goldenTerminals{err: domain.ErrTerminalNotFound}, nil, live),
		"terminal_unavailable":  reader("active", goldenTerminals{err: errors.New("db down")}, nil, live),
		"terminal_unsupported":  reader("active", nil, nil, nil),
	}
	for name, r := range outcomes {
		status, body := goldenServe(t, r, "/outcomes?expected_generation=3")
		if status != 200 {
			t.Fatalf("%s: %d %s", name, status, body)
		}
		goldenCompare(t, name, body)
	}

	req := executioncontract.CommandRequest{Identity: goldenID, CommandID: "cmd-0001", Command: executioncontract.End, ActorID: "actor-never-exposed", RequestedAt: goldenTime("2026-10-05T10:00:00Z")}
	held := false
	applied := &executioncontract.CommandOutcome{CommandRequest: req, Status: "applied", ResultAt: goldenTime("2026-10-05T10:00:01Z"), Sequence: 40, Effect: "closing_started", Held: &held}
	rejected := &executioncontract.CommandOutcome{CommandRequest: req, Status: "rejected", ReasonCode: executioncontract.ReasonStaleGeneration, ResultAt: goldenTime("2026-10-05T10:00:01Z")}
	commands := map[string]domain.AIRuntimeExecutionCommandReader{
		"command_pending":      goldenCommands{record: &domain.AIRuntimeExecutionCommandRecord{Request: req}},
		"command_not_recorded": goldenCommands{},
		"command_unavailable":  goldenCommands{err: errors.New("db down")},
		"command_applied":      goldenCommands{record: &domain.AIRuntimeExecutionCommandRecord{Request: req, Outcome: applied}},
		"command_rejected":     goldenCommands{record: &domain.AIRuntimeExecutionCommandRecord{Request: req, Outcome: rejected}},
	}
	for name, c := range commands {
		status, body := goldenServe(t, reader("active", nil, c, nil), "/execution/commands/cmd-0001?expected_generation=3")
		if status != 200 {
			t.Fatalf("%s: %d %s", name, status, body)
		}
		goldenCompare(t, name, body)
	}

	// Business read failure is an availability-tagged unavailable section, never a guess.
	business = goldenBindings{err: errors.New("db down")}
	status, body := goldenServe(t, reader("active", goldenTerminals{stored: goldenStored(nil)}, nil, down), "/outcomes?expected_generation=3")
	if status != 200 {
		t.Fatal(status)
	}
	goldenCompare(t, "business_unavailable", body)
	business = goldenBindings{status: "live"}

	// execution section shapes: available Runtime read with Hold.
	status, body = goldenServe(t, reader("active", goldenTerminals{err: domain.ErrTerminalNotFound}, nil, live), "/outcomes?expected_generation=3")
	if status != 200 {
		t.Fatal(status)
	}
	goldenCompare(t, "execution_available_hold", body)

	status, body = goldenServe(t, nil, "/outcomes?expected_generation=3")
	if status != 503 {
		t.Fatal(status)
	}
	goldenCompare(t, "error_disabled", body)
	status, body = goldenServe(t, reader("active", nil, nil, nil), "/outcomes?expected_generation=2")
	if status != 409 {
		t.Fatal(status)
	}
	goldenCompare(t, "error_stale_generation", body)
	status, body = goldenServe(t, reader("active", goldenTerminals{err: errors.New("db down")}, nil, down), "/outcomes?expected_generation=3")
	if status != 503 {
		t.Fatal(status)
	}
	goldenCompare(t, "error_unavailable", body)
}
