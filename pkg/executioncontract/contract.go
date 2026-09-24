// Package executioncontract defines the P0 execution evidence protocol. It does
// not own the merchant's business session or commercial state.
package executioncontract

import (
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
	Sequence   uint64       `json:"sequence"`
	Kind       EvidenceKind `json:"kind"`
	Phase      Phase        `json:"phase"`
	ReasonCode ReasonCode   `json:"reason_code,omitempty"`
	OccurredAt time.Time    `json:"occurred_at"`
	Healthy    *bool        `json:"healthy,omitempty"`
}

type State struct {
	Identity
	Sequence       uint64     `json:"sequence"`
	Phase          Phase      `json:"phase"`
	RuntimeReady   bool       `json:"runtime_ready"`
	FirstBroadcast bool       `json:"first_ai_broadcast"`
	Healthy        *bool      `json:"healthy,omitempty"`
	TerminalReason ReasonCode `json:"terminal_reason,omitempty"`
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
		if current.Phase != Preparing || event.Phase != Ready {
			return current, fmt.Errorf("%s: runtime ready phase", ReasonInvalidLifecycleState)
		}
		next.RuntimeReady = true
	case FirstAIBroadcast:
		if !current.RuntimeReady || (event.Phase != Warming && event.Phase != Selling) {
			return current, fmt.Errorf("%s: first broadcast requires ready", ReasonRuntimeNotReady)
		}
		next.FirstBroadcast = true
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
	if event.Phase == Ended && event.ReasonCode != ReasonNormalEnd && event.ReasonCode != ReasonMerchantEmergencyEnd {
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
}

type CommandOutcome struct {
	CommandRequest
	Status     string     `json:"status"` // accepted, applied, rejected
	ReasonCode ReasonCode `json:"reason_code,omitempty"`
	ResultAt   time.Time  `json:"result_at"`
	Sequence   uint64     `json:"sequence,omitempty"`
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
	case Hold, Resume, Interrupt, End, EmergencyEnd:
	default:
		return ReasonRejectedCommand
	}
	if !capabilities.Supports("command." + string(req.Command)) {
		return ReasonUnsupportedCapability
	}
	return ""
}
