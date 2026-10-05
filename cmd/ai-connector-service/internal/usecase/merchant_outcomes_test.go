package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

var moID = executioncontract.Identity{TenantID: "t1", BusinessSessionID: "s1", RuntimeSessionID: "rt1", Generation: "g1"}

type moSessions struct {
	session *domain.AIRuntimeSession
	err     error
	calls   int
}

func (f *moSessions) GetRuntimeSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	f.calls++
	return f.session, f.err
}

type moTerminals struct {
	stored *domain.StoredTerminal
	err    error
	reads  int
}

func (f *moTerminals) RecordTerminal(context.Context, executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
	panic("the merchant reader must never write a terminal record")
}
func (f *moTerminals) GetTerminal(_ context.Context, tenant, session, generation string) (*domain.StoredTerminal, error) {
	f.reads++
	if tenant != moID.TenantID || session != moID.BusinessSessionID || generation != moID.Generation {
		return nil, errors.New("terminal read must be pinned to the authoritative identity and generation")
	}
	return f.stored, f.err
}
func (f *moTerminals) LatestTerminal(context.Context, string, string) (*domain.StoredTerminal, error) {
	panic("the merchant reader must never select the latest record")
}

type moCommands struct {
	record *domain.AIRuntimeExecutionCommandRecord
	err    error
	got    executioncontract.Identity
}

func (f *moCommands) ReadExecutionCommand(_ context.Context, id executioncontract.Identity, _ string) (*domain.AIRuntimeExecutionCommandRecord, error) {
	f.got = id
	return f.record, f.err
}

type moRuntime struct {
	state executioncontract.State
	err   error
}

func (f *moRuntime) GetExecution(context.Context, string) (executioncontract.State, executioncontract.Capabilities, error) {
	return f.state, executioncontract.Capabilities{}, f.err
}
func (f *moRuntime) RequestExecutionCommand(context.Context, string, executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	panic("the merchant reader must never send a command")
}

func moSession() *domain.AIRuntimeSession {
	return &domain.AIRuntimeSession{TenantID: moID.TenantID, StreamSessionID: moID.BusinessSessionID, RuntimeSessionID: moID.RuntimeSessionID, Status: "active",
		Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": moID.Generation}}
}

func moStored() *domain.StoredTerminal {
	at := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	class := executioncontract.FailureRuntimeError
	secret := "livekit-room-secret"
	rec := executioncontract.TerminalRecord{
		Identity: moID, TerminalPhase: executioncontract.Failed, ReasonCode: executioncontract.ReasonExecutionFailed, FailureClass: &class,
		BusinessOutcome: executioncontract.OutcomeFailed, Source: executioncontract.SourceRuntime,
		CommandRef: &executioncontract.CommandRef{CommandID: "c1", ActorID: "actor-secret"}, TerminalSequence: 9, FirstAIBroadcast: true,
		FirstPlayableEvidenceID: &secret, TerminalAt: at, RecordedAt: at,
		Cleanup:      executioncontract.Cleanup{Status: executioncontract.CleanupRetrying, Attempts: 2, Refs: executioncontract.CleanupRefs{LiveKitRoom: &secret, Media: &secret}},
		EvidenceRefs: executioncontract.EvidenceRefs{DiagnosticRef: &secret, LedgerRef: &secret},
	}.Seal()
	return &domain.StoredTerminal{TerminalRecord: rec, ReceivedAt: at}
}

func newMO(s *moSessions, t *moTerminals, c *moCommands, r RuntimeExecutionClient) MerchantOutcomesReader {
	deps := MerchantOutcomesDeps{Sessions: s, Clock: func() time.Time { return time.Date(2026, 10, 5, 11, 0, 0, 0, time.UTC) }}
	if t != nil {
		deps.Terminals = t
	}
	if c != nil {
		deps.Commands = c
	}
	deps.Execution = r
	return NewMerchantOutcomesReader(deps)
}

func TestMerchantOutcomesStaleGenerationAndForeignSession(t *testing.T) {
	term := &moTerminals{err: domain.ErrTerminalNotFound}
	reader := newMO(&moSessions{session: moSession()}, term, nil, nil)
	_, err := reader.ReadOutcomes(context.Background(), moID.TenantID, moID.BusinessSessionID, "g0")
	var stale *MerchantOutcomesStaleError
	if !errors.As(err, &stale) || stale.Current != "g1" || term.reads != 0 {
		t.Fatalf("stale generation must be refused before any terminal read: %v reads=%d", err, term.reads)
	}
	for _, bad := range []string{"", "  ", strings.Repeat("x", 129)} {
		if _, err := reader.ReadOutcomes(context.Background(), moID.TenantID, moID.BusinessSessionID, bad); !errors.Is(err, ErrMerchantOutcomesBadRequest) {
			t.Fatalf("expected_generation %q: %v", bad, err)
		}
	}
	foreign := newMO(&moSessions{err: domain.ErrAIRuntimeSessionNotFound}, term, nil, nil)
	if _, err := foreign.ReadOutcomes(context.Background(), "other", moID.BusinessSessionID, "g1"); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) || term.reads != 0 {
		t.Fatalf("foreign session must be non-disclosing and unread: %v", err)
	}
	if _, err := newMO(&moSessions{err: errors.New("db down")}, term, nil, nil).ReadOutcomes(context.Background(), "t1", "s1", "g1"); !errors.Is(err, ErrMerchantOutcomesUnavailable) {
		t.Fatalf("session store outage: %v", err)
	}
	unmarked := moSession()
	unmarked.Metadata = nil
	if _, err := newMO(&moSessions{session: unmarked}, term, nil, nil).ReadOutcomes(context.Background(), "t1", "s1", "g1"); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("a session without the execution contract is unsupported: %v", err)
	}
}

func TestMerchantOutcomesTerminalSectionsAreTagged(t *testing.T) {
	ctx := context.Background()
	notRecorded, err := newMO(&moSessions{session: moSession()}, &moTerminals{err: domain.ErrTerminalNotFound}, nil, nil).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil || notRecorded.Terminal.Availability != AvailNotRecorded || notRecorded.Terminal.Data != nil || notRecorded.Execution.Availability != AvailUnsupported {
		t.Fatalf("absent record is not_recorded, never ended: %+v %v", notRecorded, err)
	}
	if raw, _ := json.Marshal(notRecorded); strings.Contains(string(raw), `"data"`) {
		t.Fatalf("a non-available section carries no data object: %s", raw)
	}
	unsupported, err := newMO(&moSessions{session: moSession()}, nil, nil, nil).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil || unsupported.Terminal.Availability != AvailUnsupported {
		t.Fatalf("no terminal reader is unsupported: %+v %v", unsupported, err)
	}
	// Terminal store down but the Runtime readable: a complete 200 with an honest unavailable section.
	rt := &moRuntime{state: executioncontract.State{Identity: moID, Phase: executioncontract.Selling, Sequence: 3}}
	partial, err := newMO(&moSessions{session: moSession()}, &moTerminals{err: errors.New("db down")}, nil, rt).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil || partial.Terminal.Availability != AvailUnavailable || partial.Execution.Availability != AvailAvailable {
		t.Fatalf("partial read: %+v %v", partial, err)
	}
	// Nothing readable is an outage, not a fact.
	if _, err := newMO(&moSessions{session: moSession()}, &moTerminals{err: errors.New("db down")}, nil, &moRuntime{err: errors.New("boom")}).ReadOutcomes(ctx, "t1", "s1", "g1"); !errors.Is(err, ErrMerchantOutcomesUnavailable) {
		t.Fatalf("both unreadable: %v", err)
	}
	// A durable terminal survives an unreachable Runtime.
	lost, err := newMO(&moSessions{session: moSession()}, &moTerminals{stored: moStored()}, nil, &moRuntime{err: &AIRuntimeHTTPError{StatusCode: 404}}).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil || lost.Terminal.Availability != AvailAvailable || lost.Execution.Availability != AvailUnavailable || lost.Execution.Reason != "runtime_unreachable" {
		t.Fatalf("durable terminal must survive Runtime loss: %+v %v", lost, err)
	}
	// A record bound to another identity is never shown.
	other := moStored()
	other.Identity.RuntimeSessionID = "rt-other"
	mismatch, err := newMO(&moSessions{session: moSession()}, &moTerminals{stored: other}, nil, rt).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil || mismatch.Terminal.Availability != AvailUnavailable || mismatch.Terminal.Reason != "identity_mismatch" {
		t.Fatalf("identity mismatch: %+v %v", mismatch, err)
	}
	// A Runtime state for another generation is not painted.
	staleRT := &moRuntime{state: executioncontract.State{Identity: executioncontract.Identity{TenantID: "t1", BusinessSessionID: "s1", RuntimeSessionID: "rt1", Generation: "g0"}}}
	got, err := newMO(&moSessions{session: moSession()}, &moTerminals{err: domain.ErrTerminalNotFound}, nil, staleRT).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil || got.Execution.Availability != AvailUnavailable || got.Execution.Reason != "identity_mismatch" {
		t.Fatalf("stale runtime identity: %+v %v", got, err)
	}
}

func TestMerchantOutcomesStripsDiagnosticsRefsAndActors(t *testing.T) {
	out, err := newMO(&moSessions{session: moSession()}, &moTerminals{stored: moStored()}, nil, nil).ReadOutcomes(context.Background(), "t1", "s1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	for _, leaked := range []string{"livekit-room-secret", "actor-secret", "evidence_refs", "record_hash", "diagnostic_ref", "refs", "command_ref", "first_playable_evidence_id", "ledger_ref"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("%q leaked into the merchant projection: %s", leaked, raw)
		}
	}
	for _, kept := range []string{`"business_outcome":"FAILED"`, `"failure_class":"runtime_error"`, `"reconciled_at":null`, `"attempts":2`, `"status":"retrying"`, `"schema":"p0.merchant_outcomes.v1"`} {
		if !strings.Contains(string(raw), kept) {
			t.Fatalf("%s missing from %s", kept, raw)
		}
	}
}

func TestMerchantCommandStatesAndNoSideEffects(t *testing.T) {
	ctx := context.Background()
	req := executioncontract.CommandRequest{Identity: moID, CommandID: "c1", Command: executioncontract.End, ActorID: "actor-secret", RequestedAt: time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)}
	read := func(c *moCommands, gen string) (*MerchantCommand, error) {
		return newMO(&moSessions{session: moSession()}, nil, c, nil).ReadCommand(ctx, "t1", "s1", "c1", gen)
	}
	if got, err := read(&moCommands{}, "g1"); err != nil || got.State != AvailNotRecorded || got.Outcome != nil {
		t.Fatalf("absent: %+v %v", got, err)
	}
	if got, err := read(&moCommands{err: errors.New("db down")}, "g1"); err != nil || got.State != AvailUnavailable {
		t.Fatalf("outage is unavailable, not pending or rejected: %+v %v", got, err)
	}
	pending := &moCommands{record: &domain.AIRuntimeExecutionCommandRecord{Request: req}}
	if got, err := read(pending, "g1"); err != nil || got.State != "pending" || got.Outcome != nil || got.Command != executioncontract.End {
		t.Fatalf("claimed without outcome is pending: %+v %v", got, err)
	}
	if pending.got != moID {
		t.Fatalf("the audit lookup must use the full authoritative identity: %+v", pending.got)
	}
	held := false
	applied := &moCommands{record: &domain.AIRuntimeExecutionCommandRecord{Request: req, Outcome: &executioncontract.CommandOutcome{CommandRequest: req, Status: "applied", ResultAt: time.Now(), Sequence: 4, Effect: "closing_started", Held: &held}}}
	got, err := read(applied, "g1")
	if err != nil || got.State != "recorded" || got.Outcome.Status != "applied" || got.Outcome.Effect != "closing_started" {
		t.Fatalf("applied: %+v %v", got, err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "actor") {
		t.Fatalf("actor identity must not be exposed: %s", raw)
	}
	var stale *MerchantOutcomesStaleError
	if _, err := read(applied, "g0"); !errors.As(err, &stale) {
		t.Fatalf("a command read pinned to another generation is stale: %v", err)
	}
	if _, err := newMO(&moSessions{session: moSession()}, nil, applied, nil).ReadCommand(ctx, "t1", "s1", "  ", "g1"); !errors.Is(err, ErrMerchantOutcomesBadRequest) {
		t.Fatalf("empty command id: %v", err)
	}
}

type moStatus struct {
	status string
	err    error
}

func (f moStatus) GetStreamStatus(context.Context, string, string) (string, error) {
	return f.status, f.err
}

func moBusiness(status string) moStatus { return moStatus{status: status} }

func moWithBusiness(b domain.StreamStatusReader, t *moTerminals) MerchantOutcomesReader {
	return NewMerchantOutcomesReader(MerchantOutcomesDeps{Sessions: &moSessions{session: moSession()}, Terminals: t, Business: b,
		Clock: func() time.Time { return time.Date(2026, 10, 5, 11, 0, 0, 0, time.UTC) }})
}

// Reconciliation lag/conflict: the durable terminal says ENDED while the business row is still live.
func TestMerchantOutcomesBusinessStatusShownNextToTerminalAndConflictVisible(t *testing.T) {
	ctx := context.Background()
	ended := moStored()
	ended.TerminalPhase, ended.ReasonCode, ended.BusinessOutcome, ended.FailureClass = executioncontract.Ended, executioncontract.ReasonNormalEnd, executioncontract.OutcomeEnded, nil
	out, err := moWithBusiness(moBusiness("live"), &moTerminals{stored: ended}).ReadOutcomes(ctx, "t1", "s1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	biz, _ := out.BusinessStatus.Data.(MerchantBusinessStatus)
	term, _ := out.Terminal.Data.(MerchantTerminal)
	if out.BusinessStatus.Availability != AvailAvailable || biz.Status != "live" || term.BusinessOutcome != executioncontract.OutcomeEnded || term.ReconciledAt != nil {
		t.Fatalf("conflict must be visible (terminal ENDED, business live, reconciled_at null): %+v", out)
	}
	// An unreadable business row is unavailable, never guessed from the terminal.
	for name, b := range map[string]moStatus{"error": {err: errors.New("db down")}, "not found": {err: domain.ErrAIRuntimeSessionNotFound},
		"empty status": {}, "hostile status": {status: "https://provider.example/?token=secret"}} {
		got, err := moWithBusiness(b, &moTerminals{stored: ended}).ReadOutcomes(ctx, "t1", "s1", "g1")
		if err != nil || got.BusinessStatus.Availability != AvailUnavailable || got.BusinessStatus.Data != nil || got.Terminal.Availability != AvailAvailable {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	if got, _ := moWithBusiness(nil, &moTerminals{stored: ended}).ReadOutcomes(ctx, "t1", "s1", "g1"); got.BusinessStatus.Availability != AvailUnsupported {
		t.Fatalf("no business reader is unsupported: %+v", got.BusinessStatus)
	}
}

// Every string reaching a workspace member is an explicit enum: stored/Runtime-supplied values are only
// length-validated, so hostile text (a URL with a token) must be replaced by a neutral value, never echoed.
func TestMerchantOutcomesNeverEchoesUnrecognizedStrings(t *testing.T) {
	hostile := "https://provider.example/?token=secret"
	cls := executioncontract.FailureClass(hostile)
	stored := moStored()
	stored.TerminalPhase, stored.ReasonCode, stored.FailureClass = executioncontract.Phase(hostile), executioncontract.ReasonCode(hostile), &cls
	stored.BusinessOutcome, stored.Source = executioncontract.BusinessOutcome(hostile), executioncontract.TerminalSource(hostile)
	stored.Cleanup.Status, stored.Cleanup.LastErrorClass = executioncontract.CleanupStatus(hostile), &hostile
	rt := &moRuntime{state: executioncontract.State{Identity: moID, Phase: executioncontract.Phase(hostile), TerminalReason: executioncontract.ReasonCode(hostile)}}
	out, err := NewMerchantOutcomesReader(MerchantOutcomesDeps{Sessions: &moSessions{session: moSession()}, Terminals: &moTerminals{stored: stored},
		Business: moBusiness(hostile), Execution: rt}).ReadOutcomes(context.Background(), "t1", "s1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	for _, leak := range []string{"provider.example", "token=secret", "secret"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("%q leaked: %s", leak, raw)
		}
	}
	term := out.Terminal.Data.(MerchantTerminal)
	if *term.Cleanup.LastErrorClass != "unknown" || term.ReasonCode != "unknown" || *term.FailureClass != "unknown" || term.Cleanup.Status != "unknown" {
		t.Fatalf("neutral fallback expected: %+v", term)
	}
	if out.BusinessStatus.Availability != AvailUnavailable {
		t.Fatalf("an unrecognized business status is unavailable: %+v", out.BusinessStatus)
	}
	// The classes the API itself records pass through.
	known := "cleanup_failed"
	stored.Cleanup.Status, stored.Cleanup.LastErrorClass = executioncontract.CleanupFailed, &known
	out, _ = NewMerchantOutcomesReader(MerchantOutcomesDeps{Sessions: &moSessions{session: moSession()}, Terminals: &moTerminals{stored: stored}}).ReadOutcomes(context.Background(), "t1", "s1", "g1")
	if got := out.Terminal.Data.(MerchantTerminal).Cleanup; *got.LastErrorClass != "cleanup_failed" || got.Status != executioncontract.CleanupFailed {
		t.Fatalf("known values must survive: %+v", got)
	}

	req := executioncontract.CommandRequest{Identity: moID, CommandID: "c1", Command: executioncontract.Command(hostile), ActorID: "a", RequestedAt: time.Now()}
	rec := &domain.AIRuntimeExecutionCommandRecord{Request: req, Outcome: &executioncontract.CommandOutcome{CommandRequest: req, Status: hostile,
		ReasonCode: executioncontract.ReasonCode(hostile), Effect: hostile, ResultAt: time.Now()}}
	cmd, err := newMO(&moSessions{session: moSession()}, nil, &moCommands{record: rec}, nil).ReadCommand(context.Background(), "t1", "s1", "c1", "g1")
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ = json.Marshal(cmd); strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "provider.example") {
		t.Fatalf("command projection leaked: %s", raw)
	}
}
