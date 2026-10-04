package executioncontract

// P0-FB-020: the API failure supervisor's additions to the frozen contracts. Everything
// here is additive and pure: no I/O and no clock. The supervisor writes the same
// C-TERMINAL-001 record shape as the Runtime, with source=api_supervisor.

import (
	"crypto/sha256"
	"fmt"
	"time"
)

// SystemFailureSupervisorActor is the principal of the supervisor's fencing command.
// Unlike SystemLiveCreditsActor it never carries a reason code: a failure is not an
// entitlement stop.
const SystemFailureSupervisorActor = "system:failure-supervisor"

// SupervisorCommandID is the deterministic id of the supervisor's fence command for one
// execution: "fsv:" + hex(SHA-256(L(identity...) L("failure_supervisor") L(command))).
// A restart or a second replica derives the same id, so the command is applied once.
func SupervisorCommandID(i Identity, command Command) string {
	return fmt.Sprintf("fsv:%x", sha256.Sum256([]byte(lengthPrefixed(
		i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation, "failure_supervisor", string(command)))))
}

// SupervisorFault is what the supervisor knows when it decides. Nothing is guessed:
// LastSequence is nil when no Runtime read ever succeeded.
type SupervisorFault struct {
	Identity Identity
	Class    FailureClass
	// DetectedAt is the supervisor's FIRST conclusive observation of the fault; it becomes terminal_at
	// (the billing boundary of a lost Runtime is measured from it). RecordedAt is the decision time
	// (zero: same as DetectedAt).
	DetectedAt              time.Time
	RecordedAt              time.Time
	LastSequence            *uint64
	FirstAIBroadcast        bool
	FirstPlayableEvidenceID *string
}

// SupervisorDiagnosticRef is the sanitized diagnostic reference stored in
// evidence_refs.diagnostic_ref: the class and the detection time only.
func SupervisorDiagnosticRef(class FailureClass, detectedAt time.Time) string {
	return "sup:" + string(class) + ":" + detectedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339)
}

// BuildSupervisorTerminal builds the sealed failed record for a fault. It is
// deterministic in its input (DetectedAt is both terminal_at and recorded_at), so a
// retry after a crash presents byte-identical content and replays instead of
// conflicting.
func BuildSupervisorTerminal(f SupervisorFault) TerminalRecord {
	at := f.DetectedAt.UTC().Truncate(time.Microsecond)
	class := f.Class
	diag := SupervisorDiagnosticRef(class, at)
	recorded := f.RecordedAt.UTC().Truncate(time.Microsecond)
	if f.RecordedAt.IsZero() || recorded.Before(at) {
		recorded = at
	}
	r := TerminalRecord{
		Identity:                f.Identity,
		TerminalPhase:           Failed,
		ReasonCode:              ReasonExecutionFailed,
		FailureClass:            &class,
		BusinessOutcome:         OutcomeFailed,
		Source:                  SourceAPISupervisor,
		FirstAIBroadcast:        f.FirstAIBroadcast,
		FirstPlayableEvidenceID: f.FirstPlayableEvidenceID,
		TerminalAt:              at,
		RecordedAt:              recorded,
		Cleanup:                 Cleanup{Status: CleanupPending},
		EvidenceRefs:            EvidenceRefs{DiagnosticRef: &diag},
	}
	if f.LastSequence != nil {
		seq := *f.LastSequence
		r.TerminalSequence = seq
		r.EvidenceRefs.LastExecutionSequence = &seq
	}
	return r.Seal()
}

// SupervisorFailureClass reports whether the supervisor itself may decide a class. Safety
// is reported by the Runtime and only mirrored (BR-CONTENT-003), and cleanup_failed is a
// cleanup status, not a supervisor decision.
func SupervisorFailureClass(c FailureClass) bool {
	switch c {
	case FailureRuntimeLost, FailureRuntimeError, FailurePlatformFailed, FailureMediaFailed, FailureControlLost:
		return true
	}
	return false
}
