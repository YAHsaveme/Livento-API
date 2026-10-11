// Package executioncontract defines the P0 execution evidence protocol. It does
// not own the merchant's business session or commercial state.
package executioncontract

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
)

const Version = "p0.execution.v1"

type Phase string

const (
	Preparing Phase = "preparing"
	Ready     Phase = "ready"
	Warming   Phase = "warming"
	Selling   Phase = "selling"
	Closing   Phase = "closing"
	Ending    Phase = "ending"
	Ended     Phase = "ended"
	Failed    Phase = "failed"
)

type EvidenceKind string

const (
	RuntimeReady     EvidenceKind = "runtime_ready"
	FirstAIBroadcast EvidenceKind = "first_ai_broadcast"
	Health           EvidenceKind = "health"
	PhaseChanged     EvidenceKind = "phase_changed"
	Terminal         EvidenceKind = "terminal"
)

type ReasonCode string

const (
	ReasonNormalEnd             ReasonCode = "normal_end"
	ReasonMerchantEmergencyEnd  ReasonCode = "merchant_emergency_end"
	ReasonExecutionFailed       ReasonCode = "execution_failed"
	ReasonUnsupportedCapability ReasonCode = "unsupported_capability"
	ReasonInvalidLifecycleState ReasonCode = "invalid_lifecycle_state"
	ReasonStaleGeneration       ReasonCode = "stale_generation"
	ReasonStaleSequence         ReasonCode = "stale_sequence"
	ReasonAlreadyTerminal       ReasonCode = "already_terminal"
	ReasonRejectedCommand       ReasonCode = "rejected_command"
	ReasonAppliedCommand        ReasonCode = "applied_command"
	ReasonRuntimeNotReady       ReasonCode = "runtime_not_ready"
	// C-RESCUE-CMD-001 alignment: a reused command_id with another intent,
	// and a legacy control route used on a P0 session.
	ReasonDuplicateCommandConflict ReasonCode = "duplicate_command_conflict"
	ReasonUseExecutionCommand      ReasonCode = "use_execution_command"
)

type Identity struct {
	TenantID          string `json:"tenant_id"`
	BusinessSessionID string `json:"business_session_id"`
	RuntimeSessionID  string `json:"runtime_session_id"`
	Generation        string `json:"generation"`
}

func (i Identity) Valid() bool {
	return strings.TrimSpace(i.TenantID) != "" && strings.TrimSpace(i.BusinessSessionID) != "" &&
		strings.TrimSpace(i.RuntimeSessionID) != "" && strings.TrimSpace(i.Generation) != ""
}

type Capabilities struct {
	Version   string   `json:"version"`
	Available []string `json:"available"`
}

func (c Capabilities) Supports(required ...string) bool {
	if c.Version != Version {
		return false
	}
	set := make(map[string]bool, len(c.Available))
	for _, capability := range c.Available {
		set[capability] = true
	}
	for _, capability := range required {
		if !set[capability] {
			return false
		}
	}
	return true
}

type Evidence struct {
	Identity
	Sequence         uint64          `json:"sequence"`
	Kind             EvidenceKind    `json:"kind"`
	Phase            Phase           `json:"phase"`
	ReasonCode       ReasonCode      `json:"reason_code,omitempty"`
	OccurredAt       time.Time       `json:"occurred_at"`
	Healthy          *bool           `json:"healthy,omitempty"`
	MediaReadiness   *MediaReadiness `json:"media_readiness,omitempty"`
	OpeningTurnID    string          `json:"opening_turn_id,omitempty"`
	MediaUtteranceID string          `json:"media_utterance_id,omitempty"`
	MediaEvidenceID  string          `json:"media_evidence_id,omitempty"`
}

type MediaReadiness struct {
	ReadinessID   string `json:"readiness_id"`
	DestinationID string `json:"destination_id"`
	SourceID      string `json:"source_id"`
	MediaReady    bool   `json:"media_ready"`
	PlatformReady bool   `json:"platform_ready"`
}

func (m *MediaReadiness) Ready() bool {
	return m != nil && m.ReadinessID != "" && m.DestinationID != "" && m.SourceID != "" && m.MediaReady && m.PlatformReady
}

// StartCommandID identifies one semantic start for an exact execution.
// Length-prefixed UTF-8 matches Runtime, including IDs containing delimiters.
func StartCommandID(i Identity) string {
	var input strings.Builder
	for _, value := range []string{i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation} {
		fmt.Fprintf(&input, "%d:%s", len(value), value)
	}
	return fmt.Sprintf("start:%x", sha256.Sum256([]byte(input.String())))
}

type State struct {
	Identity
	Sequence                uint64          `json:"sequence"`
	Phase                   Phase           `json:"phase"`
	RuntimeReady            bool            `json:"runtime_ready"`
	FirstBroadcast          bool            `json:"first_ai_broadcast"`
	Healthy                 *bool           `json:"healthy,omitempty"`
	TerminalReason          ReasonCode      `json:"terminal_reason,omitempty"`
	MediaReadiness          *MediaReadiness `json:"media_readiness,omitempty"`
	ApprovedEnvelopeHash    string          `json:"approved_envelope_hash,omitempty"`
	StartCommandID          string          `json:"start_command_id,omitempty"`
	OpeningTurnID           string          `json:"opening_turn_id,omitempty"`
	FirstPlayableEvidenceID string          `json:"first_playable_evidence_id,omitempty"`
	Hold                    *HoldState      `json:"hold,omitempty"`
}

// HoldState is the C-RESCUE-CMD-001 orthogonal AI Hold flag. It is not a
// Phase and never maps to business paused.
type HoldState struct {
	Held             bool       `json:"held"`
	HoldCommandID    string     `json:"hold_command_id,omitempty"`
	HeldAt           *time.Time `json:"held_at,omitempty"`
	ResumedCommandID string     `json:"resumed_command_id,omitempty"`
	ResumedAt        *time.Time `json:"resumed_at,omitempty"`
}

// LegacyRuntimePhaseHint is deliberately conservative. An active provider
// session has not proved RUNTIME_READY or FIRST_AI_BROADCAST, and a stopped
// provider session has not proved durable terminal reconciliation.
func LegacyRuntimePhaseHint(status string) (Phase, bool) {
	switch status {
	case "starting", "active":
		return Preparing, true
	case "stopping":
		return Ending, true
	case "failed":
		return Failed, true
	default:
		return "", false
	}
}

var transitions = map[Phase]map[Phase]bool{
	Preparing: {Ready: true, Failed: true, Ending: true},
	Ready:     {Warming: true, Ending: true, Failed: true},
	Warming:   {Selling: true, Closing: true, Ending: true, Failed: true},
	Selling:   {Closing: true, Ending: true, Failed: true},
	Closing:   {Ending: true, Failed: true},
	Ending:    {Ended: true, Failed: true},
}

// Apply is a pure validation/reducer seam. Consumers persist State under their
// own execution-scoped lock; a late success cannot erase a failure.
func Apply(current State, event Evidence) (State, error) {
	if !current.Identity.Valid() || !event.Identity.Valid() {
		return current, errors.New("invalid execution identity")
	}
	if current.Identity != event.Identity {
		return current, fmt.Errorf("%s: execution identity mismatch", ReasonStaleGeneration)
	}
	if event.Sequence <= current.Sequence {
		return current, fmt.Errorf("%s: sequence must increase", ReasonStaleSequence)
	}
	if current.Phase == Ended || current.Phase == Failed {
		return current, fmt.Errorf("%s: terminal phase is immutable", ReasonAlreadyTerminal)
	}
	next := current
	switch event.Kind {
	case RuntimeReady:
		if event.Phase != Ready || (current.Phase != Preparing && !CanRenewMediaReadiness(current, event.MediaReadiness)) {
			return current, fmt.Errorf("%s: runtime ready phase", ReasonInvalidLifecycleState)
		}
		next.RuntimeReady = true
		next.MediaReadiness = event.MediaReadiness
	case FirstAIBroadcast:
		if !current.RuntimeReady || (event.Phase != Warming && event.Phase != Selling) {
			return current, fmt.Errorf("%s: first broadcast requires ready", ReasonRuntimeNotReady)
		}
		if current.StartCommandID == "" || current.OpeningTurnID == "" || event.OpeningTurnID != current.OpeningTurnID ||
			!current.MediaReadiness.Ready() || event.MediaReadiness == nil || *event.MediaReadiness != *current.MediaReadiness ||
			event.MediaUtteranceID == "" || event.MediaEvidenceID == "" {
			return current, errors.New("uncorrelated_media")
		}
		if current.FirstBroadcast {
			return current, errors.New("already_live")
		}
		next.FirstBroadcast = true
		next.FirstPlayableEvidenceID = event.MediaEvidenceID
	case Health:
		if event.Healthy == nil || event.Phase != current.Phase {
			return current, fmt.Errorf("%s: health evidence", ReasonInvalidLifecycleState)
		}
		next.Healthy = event.Healthy
	case PhaseChanged, Terminal:
		if event.Phase == Ready || event.Phase == Warming || event.Phase == Selling {
			if !current.RuntimeReady {
				return current, fmt.Errorf("%s: phase requires readiness", ReasonRuntimeNotReady)
			}
		}
	default:
		return current, fmt.Errorf("%s: unknown evidence kind", ReasonInvalidLifecycleState)
	}
	if event.Phase != current.Phase && !transitions[current.Phase][event.Phase] {
		return current, fmt.Errorf("%s: %s to %s", ReasonInvalidLifecycleState, current.Phase, event.Phase)
	}
	if event.Phase == Failed && event.ReasonCode != ReasonExecutionFailed {
		return current, fmt.Errorf("%s: failure reason required", ReasonInvalidLifecycleState)
	}
	if event.Phase == Ended && event.ReasonCode != ReasonNormalEnd && event.ReasonCode != ReasonMerchantEmergencyEnd &&
		event.ReasonCode != ReasonEntitlementExhausted {
		return current, fmt.Errorf("%s: end reason required", ReasonInvalidLifecycleState)
	}
	if event.Phase == Ended || event.Phase == Failed {
		next.TerminalReason = event.ReasonCode
	}
	next.Phase, next.Sequence = event.Phase, event.Sequence
	return next, nil
}

type Command string

const (
	Start        Command = "start"
	Hold         Command = "hold"
	Resume       Command = "resume"
	Interrupt    Command = "interrupt"
	End          Command = "end"
	EmergencyEnd Command = "emergency_end"
)

type CommandRequest struct {
	Identity
	CommandID   string    `json:"command_id"`
	Command     Command   `json:"command"`
	ActorID     string    `json:"actor_id"`
	RequestedAt time.Time `json:"requested_at"`
	// EndReason is the optional FLAG-018-1 reason_code, valid only on End or
	// EmergencyEnd from SystemLiveCreditsActor over the admin plane. Absent means
	// today's behavior. It is not persisted with the request row (the command_id
	// is derived from it), only echoed in the outcome's AppliedEndReason.
	EndReason ReasonCode `json:"reason_code,omitempty"`
}

type CommandOutcome struct {
	CommandRequest
	Status        string     `json:"status"` // accepted, applied, rejected
	ReasonCode    ReasonCode `json:"reason_code,omitempty"`
	ResultAt      time.Time  `json:"result_at"`
	Sequence      uint64     `json:"sequence,omitempty"`
	OpeningTurnID string     `json:"opening_turn_id,omitempty"`
	// Effect is present only when Status is applied (C-RESCUE-CMD-001).
	Effect string `json:"effect,omitempty"`
	// Held reports the post-command Hold flag.
	Held *bool `json:"held,omitempty"`
	// AppliedEndReason is the accepted FLAG-018-1 reason bound to this command_id.
	AppliedEndReason ReasonCode `json:"end_reason,omitempty"`
}

// RescueEffects is the applied effect of each rescue command
// (C-RESCUE-CMD-001 validity table).
var RescueEffects = map[Command]string{
	Hold:         "held_at_safe_boundary",
	Resume:       "resumed",
	Interrupt:    "speech_cancelled",
	End:          "closing_started",
	EmergencyEnd: "ending_started",
}

// ExecutionEndingReasons are the reasons that may drive a P0 business stream
// to ending on Runtime ENDING evidence. It is the single place to extend
// (e.g. a system-originated end reason) without a schema change.
var ExecutionEndingReasons = map[ReasonCode]bool{
	ReasonNormalEnd:            true,
	ReasonMerchantEmergencyEnd: true,
	ReasonEntitlementExhausted: true,
}

// SystemLiveCreditsActor is the only principal allowed to attach EndReason.
const SystemLiveCreditsActor = "system:live-credits"

// LiveCreditCommandID is the deterministic id of the system end for one
// execution: "lce:" + hex(SHA-256(L(identity...) L(reason))). EmergencyEnd needs
// its own id because a command_id binds one command; it appends L("emergency_end").
func LiveCreditCommandID(i Identity, command Command) string {
	return LiveCreditCommandIDAttempt(i, command, 0)
}

// LiveCreditCommandIDAttempt: attempt 0 is the canonical id. A later attempt appends
// L("attempt") L(n) and exists only so a durably REJECTED system command (e.g. sent before the
// session was live) cannot block a later valid one; true retries reuse the same attempt.
func LiveCreditCommandIDAttempt(i Identity, command Command, attempt int) string {
	var input strings.Builder
	parts := []string{i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation, string(ReasonEntitlementExhausted)}
	if command == EmergencyEnd {
		parts = append(parts, string(EmergencyEnd))
	}
	if attempt > 0 {
		parts = append(parts, "attempt", fmt.Sprint(attempt))
	}
	for _, value := range parts {
		fmt.Fprintf(&input, "%d:%s", len(value), value)
	}
	return fmt.Sprintf("lce:%x", sha256.Sum256([]byte(input.String())))
}

// ValidEndReason reports whether a request may carry EndReason.
func (r CommandRequest) ValidEndReason() bool {
	if r.EndReason == "" {
		return true
	}
	return (r.Command == End || r.Command == EmergencyEnd) && r.ActorID == SystemLiveCreditsActor &&
		r.EndReason == ReasonEntitlementExhausted
}

// RescueCommand reports a command whose outcome is applied or rejected
// synchronously; accepted is never operator success.
func RescueCommand(c Command) bool {
	_, ok := RescueEffects[c]
	return ok
}

func ValidateCommand(state State, req CommandRequest, capabilities Capabilities) ReasonCode {
	if !req.Identity.Valid() || strings.TrimSpace(req.CommandID) == "" || req.RequestedAt.IsZero() {
		return ReasonRejectedCommand
	}
	if state.Identity != req.Identity {
		return ReasonStaleGeneration
	}
	if state.Phase == Ended || state.Phase == Failed {
		return ReasonAlreadyTerminal
	}
	switch req.Command {
	case Start, Hold, Resume, Interrupt, End, EmergencyEnd:
	default:
		return ReasonRejectedCommand
	}
	if !capabilities.Supports("command." + string(req.Command)) {
		return ReasonUnsupportedCapability
	}
	return ""
}
