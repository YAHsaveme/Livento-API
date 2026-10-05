package usecase

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-021 A1/A2: tenant-safe, read-only merchant projections of the durable
// terminal record and command audit. Nothing here writes, claims or notifies.

const (
	MerchantOutcomesSchema = "p0.merchant_outcomes.v1"
	MerchantCommandSchema  = "p0.merchant_command_outcome.v1"
	// MerchantOutcomesCapability is advertised only when the facade is enabled.
	MerchantOutcomesCapability = "merchant.outcomes.v1"

	AvailAvailable   = "available"
	AvailNotRecorded = "not_recorded"
	AvailUnavailable = "unavailable"
	AvailUnsupported = "unsupported"
)

var (
	ErrMerchantOutcomesUnavailable = errors.New("merchant outcomes: dependency unavailable")
	ErrMerchantOutcomesBadRequest  = errors.New("merchant outcomes: invalid request")
)

// MerchantOutcomesStaleError carries the generation the API currently binds.
type MerchantOutcomesStaleError struct{ Current string }

func (e *MerchantOutcomesStaleError) Error() string { return "stale_generation" }

type OutcomeSection struct {
	Availability string `json:"availability"`
	Data         any    `json:"data,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type MerchantOutcomes struct {
	Schema   string                     `json:"schema"`
	Identity executioncontract.Identity `json:"identity"`
	ReadAt   time.Time                  `json:"read_at"`
	// RuntimeSessionStatus is the AI-runtime session row status (NOT the business status).
	RuntimeSessionStatus string `json:"runtime_session_status"`
	// BusinessStatus is the stream-service session status (stream_sessions.status), independently read.
	BusinessStatus OutcomeSection `json:"business_status"`
	Execution      OutcomeSection `json:"execution"`
	Terminal       OutcomeSection `json:"terminal"`
}

type MerchantCleanup struct {
	Status         executioncontract.CleanupStatus `json:"status"`
	Attempts       int                             `json:"attempts"`
	LastErrorClass *string                         `json:"last_error_class"`
}

// MerchantTerminal is the safe projection: no refs, hashes, evidence ids or actors.
type MerchantTerminal struct {
	TerminalRecordID string                            `json:"terminal_record_id"`
	TerminalPhase    executioncontract.Phase           `json:"terminal_phase"`
	ReasonCode       executioncontract.ReasonCode      `json:"reason_code"`
	FailureClass     *executioncontract.FailureClass   `json:"failure_class"`
	BusinessOutcome  executioncontract.BusinessOutcome `json:"business_outcome"`
	Source           executioncontract.TerminalSource  `json:"source"`
	TerminalSequence uint64                            `json:"terminal_sequence"`
	FirstAIBroadcast bool                              `json:"first_ai_broadcast"`
	StopRequestedAt  *time.Time                        `json:"stop_requested_at"`
	ClosingStartedAt *time.Time                        `json:"closing_started_at"`
	EndingStartedAt  *time.Time                        `json:"ending_started_at"`
	TerminalAt       time.Time                         `json:"terminal_at"`
	RecordedAt       time.Time                         `json:"recorded_at"`
	ReceivedAt       time.Time                         `json:"received_at"`
	ReconciledAt     *time.Time                        `json:"reconciled_at"`
	Cleanup          MerchantCleanup                   `json:"cleanup"`
}

type MerchantHold struct {
	Held      bool       `json:"held"`
	HeldAt    *time.Time `json:"held_at"`
	ResumedAt *time.Time `json:"resumed_at"`
}

// MerchantExecution is the live Runtime state, minus envelope hashes, command ids and media detail.
type MerchantExecution struct {
	Phase          executioncontract.Phase      `json:"phase"`
	Sequence       uint64                       `json:"sequence"`
	RuntimeReady   bool                         `json:"runtime_ready"`
	FirstBroadcast bool                         `json:"first_ai_broadcast"`
	Healthy        *bool                        `json:"healthy"`
	TerminalReason executioncontract.ReasonCode `json:"terminal_reason,omitempty"`
	Hold           *MerchantHold                `json:"hold"`
}

type MerchantCommandOutcome struct {
	CommandID   string                       `json:"command_id"`
	Command     executioncontract.Command    `json:"command"`
	RequestedAt time.Time                    `json:"requested_at"`
	Status      string                       `json:"status"`
	ReasonCode  executioncontract.ReasonCode `json:"reason_code,omitempty"`
	ResultAt    time.Time                    `json:"result_at"`
	Sequence    uint64                       `json:"sequence,omitempty"`
	Effect      string                       `json:"effect,omitempty"`
	Held        *bool                        `json:"held,omitempty"`
}

type MerchantCommand struct {
	Schema    string                     `json:"schema"`
	Identity  executioncontract.Identity `json:"identity"`
	CommandID string                     `json:"command_id"`
	Command   executioncontract.Command  `json:"command,omitempty"`
	State     string                     `json:"state"` // pending | not_recorded | unavailable | recorded
	ReadAt    time.Time                  `json:"read_at"`
	Outcome   *MerchantCommandOutcome    `json:"outcome"`
}

type MerchantOutcomesReader interface {
	ReadOutcomes(ctx context.Context, tenantID, sessionID, expectedGeneration string) (*MerchantOutcomes, error)
	ReadCommand(ctx context.Context, tenantID, sessionID, commandID, expectedGeneration string) (*MerchantCommand, error)
}

type merchantSessions interface {
	GetRuntimeSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error)
}

type merchantBindings interface {
	GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error)
}

// MerchantBusinessStatus is the stream business session status as the stream-service row holds it.
type MerchantBusinessStatus struct {
	Status string `json:"status"`
}

type MerchantOutcomesDeps struct {
	Sessions merchantSessions
	// Bindings is the existing tenant-scoped stream-session read (same path the failure supervisor uses).
	Bindings  merchantBindings
	Terminals domain.TerminalOutcomeRepository
	Commands  domain.AIRuntimeExecutionCommandReader
	// Execution is optional live enrichment through a pure read (never the reconciling GetExecution).
	Execution RuntimeExecutionClient
	Clock     func() time.Time
}

type merchantOutcomes struct{ MerchantOutcomesDeps }

func NewMerchantOutcomesReader(d MerchantOutcomesDeps) MerchantOutcomesReader {
	if d.Clock == nil {
		d.Clock = func() time.Time { return time.Now().UTC() }
	}
	return &merchantOutcomes{d}
}

// bind resolves the authoritative identity from the tenant-scoped session and
// pins it to the caller's expected generation.
func (m *merchantOutcomes) bind(ctx context.Context, tenantID, sessionID, expected string) (*domain.AIRuntimeSession, executioncontract.Identity, error) {
	expected = strings.TrimSpace(expected)
	if expected == "" || utf8.RuneCountInString(expected) > maxExpectedGenerationLength {
		return nil, executioncontract.Identity{}, ErrMerchantOutcomesBadRequest
	}
	session, err := m.Sessions.GetRuntimeSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(sessionID))
	if err != nil {
		if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
			return nil, executioncontract.Identity{}, err
		}
		return nil, executioncontract.Identity{}, ErrMerchantOutcomesUnavailable
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return nil, executioncontract.Identity{}, err // execution contract unavailable
	}
	if identity.Generation != expected {
		return nil, identity, &MerchantOutcomesStaleError{Current: identity.Generation}
	}
	return session, identity, nil
}

func (m *merchantOutcomes) ReadOutcomes(ctx context.Context, tenantID, sessionID, expected string) (*MerchantOutcomes, error) {
	session, identity, err := m.bind(ctx, tenantID, sessionID, expected)
	if err != nil {
		return nil, err
	}
	out := &MerchantOutcomes{Schema: MerchantOutcomesSchema, Identity: identity, ReadAt: m.Clock().UTC(), RuntimeSessionStatus: session.Status}
	out.BusinessStatus = m.business(ctx, identity)
	out.Terminal = m.terminal(ctx, identity)
	out.Execution = m.execution(ctx, identity)
	if out.Terminal.Availability == AvailUnavailable && out.Execution.Availability != AvailAvailable {
		return nil, ErrMerchantOutcomesUnavailable // nothing readable: an outage, not a fact
	}
	return out, nil
}

func (m *merchantOutcomes) business(ctx context.Context, id executioncontract.Identity) OutcomeSection {
	if m.Bindings == nil {
		return OutcomeSection{Availability: AvailUnsupported}
	}
	b, err := m.Bindings.GetStreamBinding(ctx, id.TenantID, id.BusinessSessionID)
	switch {
	case err != nil || b == nil:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "business_store_unavailable"}
	case b.TenantID != id.TenantID || b.StreamSessionID != id.BusinessSessionID || b.StreamStatus == "":
		return OutcomeSection{Availability: AvailUnavailable, Reason: "identity_mismatch"}
	}
	return OutcomeSection{Availability: AvailAvailable, Data: MerchantBusinessStatus{Status: b.StreamStatus}}
}

func (m *merchantOutcomes) terminal(ctx context.Context, id executioncontract.Identity) OutcomeSection {
	if m.Terminals == nil {
		return OutcomeSection{Availability: AvailUnsupported}
	}
	stored, err := m.Terminals.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	switch {
	case errors.Is(err, domain.ErrTerminalNotFound):
		return OutcomeSection{Availability: AvailNotRecorded}
	case err != nil || stored == nil:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "terminal_store_unavailable"}
	case stored.Identity != id:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "identity_mismatch"}
	}
	r := stored.TerminalRecord
	return OutcomeSection{Availability: AvailAvailable, Data: MerchantTerminal{
		TerminalRecordID: r.TerminalRecordID, TerminalPhase: r.TerminalPhase, ReasonCode: r.ReasonCode,
		FailureClass: r.FailureClass, BusinessOutcome: r.BusinessOutcome, Source: r.Source,
		TerminalSequence: r.TerminalSequence, FirstAIBroadcast: r.FirstAIBroadcast,
		StopRequestedAt: r.StopRequestedAt, ClosingStartedAt: r.ClosingStartedAt, EndingStartedAt: r.EndingStartedAt,
		TerminalAt: r.TerminalAt, RecordedAt: r.RecordedAt, ReceivedAt: stored.ReceivedAt, ReconciledAt: stored.ReconciledAt,
		Cleanup: MerchantCleanup{Status: r.Cleanup.Status, Attempts: r.Cleanup.Attempts, LastErrorClass: r.Cleanup.LastErrorClass},
	}}
}

func (m *merchantOutcomes) execution(ctx context.Context, id executioncontract.Identity) OutcomeSection {
	if m.Execution == nil {
		return OutcomeSection{Availability: AvailUnsupported}
	}
	state, _, err := m.Execution.GetExecution(ctx, id.RuntimeSessionID)
	switch {
	case err != nil && executionUnreachable(err):
		return OutcomeSection{Availability: AvailUnavailable, Reason: "runtime_unreachable"}
	case err != nil:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "runtime_error"}
	case state.Identity != id:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "identity_mismatch"}
	}
	e := MerchantExecution{Phase: state.Phase, Sequence: state.Sequence, RuntimeReady: state.RuntimeReady,
		FirstBroadcast: state.FirstBroadcast, Healthy: state.Healthy, TerminalReason: state.TerminalReason}
	if h := state.Hold; h != nil {
		e.Hold = &MerchantHold{Held: h.Held, HeldAt: h.HeldAt, ResumedAt: h.ResumedAt}
	}
	return OutcomeSection{Availability: AvailAvailable, Data: e}
}

func (m *merchantOutcomes) ReadCommand(ctx context.Context, tenantID, sessionID, commandID, expected string) (*MerchantCommand, error) {
	commandID = strings.TrimSpace(commandID)
	if commandID == "" || utf8.RuneCountInString(commandID) > maxExpectedGenerationLength {
		return nil, ErrMerchantOutcomesBadRequest
	}
	_, identity, err := m.bind(ctx, tenantID, sessionID, expected)
	if err != nil {
		return nil, err
	}
	out := &MerchantCommand{Schema: MerchantCommandSchema, Identity: identity, CommandID: commandID, ReadAt: m.Clock().UTC()}
	if m.Commands == nil {
		out.State = AvailUnavailable
		return out, nil
	}
	record, err := m.Commands.ReadExecutionCommand(ctx, identity, commandID)
	switch {
	case err != nil:
		out.State = AvailUnavailable
	case record == nil:
		out.State = AvailNotRecorded
	case record.Outcome == nil:
		out.State, out.Command = "pending", record.Request.Command
	default:
		o := record.Outcome
		out.State, out.Command = "recorded", record.Request.Command
		out.Outcome = &MerchantCommandOutcome{CommandID: o.CommandID, Command: o.Command, RequestedAt: o.RequestedAt.UTC(),
			Status: o.Status, ReasonCode: o.ReasonCode, ResultAt: o.ResultAt.UTC(), Sequence: o.Sequence, Effect: o.Effect, Held: o.Held}
	}
	return out, nil
}
