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

// MerchantBusinessStatus is the stream business session status as the stream-service row holds it.
type MerchantBusinessStatus struct {
	Status string `json:"status"`
}

type MerchantOutcomesDeps struct {
	Sessions merchantSessions
	// Business is the tenant-scoped, read-only stream status read (no startup-eligibility joins).
	Business  domain.StreamStatusReader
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
	if m.Business == nil {
		return OutcomeSection{Availability: AvailUnsupported}
	}
	status, err := m.Business.GetStreamStatus(ctx, id.TenantID, id.BusinessSessionID)
	switch {
	case err != nil:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "business_store_unavailable"}
	case !businessStatuses[status]:
		return OutcomeSection{Availability: AvailUnavailable, Reason: "unrecognized_status"}
	}
	return OutcomeSection{Availability: AvailAvailable, Data: MerchantBusinessStatus{Status: status}}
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
		TerminalRecordID: executioncontract.TerminalRecordID(id), TerminalPhase: safe(r.TerminalPhase, phases, "unknown"), ReasonCode: safeReason(r.ReasonCode),
		FailureClass: safeFailureClass(r.FailureClass), BusinessOutcome: safe(r.BusinessOutcome, outcomes, "unknown"), Source: safe(r.Source, sources, "unknown"),
		TerminalSequence: r.TerminalSequence, FirstAIBroadcast: r.FirstAIBroadcast,
		StopRequestedAt: r.StopRequestedAt, ClosingStartedAt: r.ClosingStartedAt, EndingStartedAt: r.EndingStartedAt,
		TerminalAt: r.TerminalAt, RecordedAt: r.RecordedAt, ReceivedAt: stored.ReceivedAt, ReconciledAt: stored.ReconciledAt,
		Cleanup: MerchantCleanup{Status: safe(r.Cleanup.Status, cleanupStatuses, "unknown"), Attempts: r.Cleanup.Attempts, LastErrorClass: safeCleanupErrorClass(r.Cleanup.LastErrorClass)},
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
	e := MerchantExecution{Phase: safe(state.Phase, phases, "unknown"), Sequence: state.Sequence, RuntimeReady: state.RuntimeReady,
		FirstBroadcast: state.FirstBroadcast, Healthy: state.Healthy, TerminalReason: safeReasonOpt(state.TerminalReason)}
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
		out.State, out.Command = "pending", safe(record.Request.Command, commands, "unknown")
	default:
		o := record.Outcome
		out.State, out.Command = "recorded", safe(record.Request.Command, commands, "unknown")
		out.Outcome = &MerchantCommandOutcome{CommandID: commandID, Command: out.Command, RequestedAt: o.RequestedAt.UTC(),
			Status: safe(o.Status, commandStatuses, "unknown"), ReasonCode: safeReasonOpt(o.ReasonCode), ResultAt: o.ResultAt.UTC(), Sequence: o.Sequence, Effect: safeEffect(o.Effect), Held: o.Held}
	}
	return out, nil
}

// Projection boundary: every string that reaches a workspace member is an explicit enum. Stored and
// Runtime-supplied values are only length-validated (or not validated at all), so an unrecognized value could
// carry provider text or a token; it is replaced by a neutral "unknown" and never echoed.

func set[T comparable](values ...T) map[T]bool {
	m := make(map[T]bool, len(values))
	for _, v := range values {
		m[v] = true
	}
	return m
}

func safe[T ~string](v T, allowed map[T]bool, fallback T) T {
	if allowed[v] {
		return v
	}
	return fallback
}

var (
	phases = set(executioncontract.Preparing, executioncontract.Ready, executioncontract.Warming, executioncontract.Selling,
		executioncontract.Closing, executioncontract.Ending, executioncontract.Ended, executioncontract.Failed)
	reasons = set(executioncontract.ReasonNormalEnd, executioncontract.ReasonMerchantEmergencyEnd, executioncontract.ReasonExecutionFailed,
		executioncontract.ReasonUnsupportedCapability, executioncontract.ReasonInvalidLifecycleState, executioncontract.ReasonStaleGeneration,
		executioncontract.ReasonStaleSequence, executioncontract.ReasonAlreadyTerminal, executioncontract.ReasonRejectedCommand,
		executioncontract.ReasonAppliedCommand, executioncontract.ReasonRuntimeNotReady, executioncontract.ReasonDuplicateCommandConflict,
		executioncontract.ReasonUseExecutionCommand, executioncontract.ReasonPreLiveCancel, executioncontract.ReasonEntitlementExhausted)
	failureClasses = set(executioncontract.FailureRuntimeLost, executioncontract.FailureRuntimeError, executioncontract.FailurePlatformFailed,
		executioncontract.FailureMediaFailed, executioncontract.FailureCleanupFailed, executioncontract.FailureSafetyFailed, executioncontract.FailureControlLost)
	outcomes        = set(executioncontract.OutcomeEnded, executioncontract.OutcomeFailed, executioncontract.OutcomeCanceled)
	sources         = set(executioncontract.SourceRuntime, executioncontract.SourceAPISupervisor, executioncontract.SourceMerchantCommand)
	cleanupStatuses = set(executioncontract.CleanupPending, executioncontract.CleanupSucceeded, executioncontract.CleanupRetrying, executioncontract.CleanupFailed)
	// The only cleanup error classes the API itself records (stream-service sanitized outcomes).
	cleanupErrorClasses = set("cleanup_retry", "cleanup_failed")
	commands            = set(executioncontract.Hold, executioncontract.Resume, executioncontract.Interrupt, executioncontract.End, executioncontract.EmergencyEnd, executioncontract.Start)
	commandStatuses     = set("accepted", "applied", "rejected")
	businessStatuses    = set("draft", "scheduled", "preparing", "ready", "live", "paused", "ending", "ended", "canceled", "failed")
	effects             = func() map[string]bool {
		m := map[string]bool{}
		for _, e := range executioncontract.RescueEffects {
			m[e] = true
		}
		return m
	}()
)

func safeReason(v executioncontract.ReasonCode) executioncontract.ReasonCode {
	return safe(v, reasons, "unknown")
}

func safeReasonOpt(v executioncontract.ReasonCode) executioncontract.ReasonCode {
	if v == "" {
		return ""
	}
	return safeReason(v)
}

func safeFailureClass(v *executioncontract.FailureClass) *executioncontract.FailureClass {
	if v == nil {
		return nil
	}
	c := safe(*v, failureClasses, "unknown")
	return &c
}

func safeCleanupErrorClass(v *string) *string {
	if v == nil {
		return nil
	}
	c := "unknown"
	if cleanupErrorClasses[*v] {
		c = *v
	}
	return &c
}

func safeEffect(v string) string {
	if v == "" || effects[v] {
		return v
	}
	return "unknown"
}
