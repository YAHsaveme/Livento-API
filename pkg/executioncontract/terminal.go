package executioncontract

// C-TERMINAL-001: durable terminal outcome record, identity, canonical hash and
// the pure precedence reducer. This file changes no live behavior: Apply (the
// evidence reducer) is deliberately untouched, and nothing here is wired to a
// producer. The Runtime twin is application/execution_contract.py; both load
// testdata/terminal_record_v1.json byte-for-byte.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	TerminalSchema = "p0.terminal.v1"
	// TerminalCapability is advertised by the Runtime only with a durable store.
	TerminalCapability = "execution.terminal.v1"

	ReasonPreLiveCancel        ReasonCode = "pre_live_cancel"
	ReasonEntitlementExhausted ReasonCode = "entitlement_exhausted"

	maxTerminalField = 255
	maxTerminalRef   = 512
)

type FailureClass string

const (
	FailureRuntimeLost    FailureClass = "runtime_lost"
	FailureRuntimeError   FailureClass = "runtime_error"
	FailurePlatformFailed FailureClass = "platform_failed"
	FailureMediaFailed    FailureClass = "media_failed"
	FailureCleanupFailed  FailureClass = "cleanup_failed"
	FailureSafetyFailed   FailureClass = "safety_failed"
	FailureControlLost    FailureClass = "control_lost"
)

type BusinessOutcome string

const (
	OutcomeEnded    BusinessOutcome = "ENDED"
	OutcomeFailed   BusinessOutcome = "FAILED"
	OutcomeCanceled BusinessOutcome = "CANCELED"
)

type TerminalSource string

const (
	SourceRuntime         TerminalSource = "runtime"
	SourceAPISupervisor   TerminalSource = "api_supervisor"
	SourceMerchantCommand TerminalSource = "merchant_command"
)

type CleanupStatus string

const (
	CleanupPending   CleanupStatus = "pending"
	CleanupSucceeded CleanupStatus = "succeeded"
	CleanupRetrying  CleanupStatus = "retrying"
	CleanupFailed    CleanupStatus = "failed"
)

type CommandRef struct {
	CommandID string `json:"command_id"`
	ActorID   string `json:"actor_id"`
}

type CleanupRefs struct {
	Media        *string `json:"media"`
	LiveKitRoom  *string `json:"livekit_room"`
	Egress       *string `json:"egress"`
	PlatformLive *string `json:"platform_live"`
}

type Cleanup struct {
	Status         CleanupStatus `json:"status"`
	Attempts       int           `json:"attempts"`
	LastErrorClass *string       `json:"last_error_class"`
	Refs           CleanupRefs   `json:"refs"`
}

type EvidenceRefs struct {
	LastExecutionSequence *uint64 `json:"last_execution_sequence"`
	UsageFinalRef         *string `json:"usage_final_ref"`
	LedgerRef             *string `json:"ledger_ref"`
	DiagnosticRef         *string `json:"diagnostic_ref"`
}

// TerminalRecord is the producer-owned record. RecordHash covers only the
// immutable terminal core (see TerminalRecordHash); Cleanup and EvidenceRefs
// are mutable, monotonic, and never part of conflict detection.
type TerminalRecord struct {
	Identity                Identity        `json:"identity"`
	TerminalRecordID        string          `json:"terminal_record_id"`
	TerminalPhase           Phase           `json:"terminal_phase"`
	ReasonCode              ReasonCode      `json:"reason_code"`
	FailureClass            *FailureClass   `json:"failure_class"`
	BusinessOutcome         BusinessOutcome `json:"business_outcome"`
	Source                  TerminalSource  `json:"source"`
	CommandRef              *CommandRef     `json:"command_ref"`
	TerminalSequence        uint64          `json:"terminal_sequence"`
	FirstAIBroadcast        bool            `json:"first_ai_broadcast"`
	FirstPlayableEvidenceID *string         `json:"first_playable_evidence_id"`
	StopRequestedAt         *time.Time      `json:"stop_requested_at"`
	ClosingStartedAt        *time.Time      `json:"closing_started_at"`
	EndingStartedAt         *time.Time      `json:"ending_started_at"`
	TerminalAt              time.Time       `json:"terminal_at"`
	RecordedAt              time.Time       `json:"recorded_at"`
	Cleanup                 Cleanup         `json:"cleanup"`
	EvidenceRefs            EvidenceRefs    `json:"evidence_refs"`
	RecordHash              string          `json:"record_hash"`
}

var ErrInvalidTerminalRecord = errors.New("invalid terminal record")

func lengthPrefixed(values ...string) string {
	var b strings.Builder
	for _, v := range values {
		fmt.Fprintf(&b, "%d:%s", len(v), v)
	}
	return b.String()
}

// TerminalRecordID is "tr:" + hex(SHA-256(L(tenant) L(session) L(runtime) L(generation))).
func TerminalRecordID(i Identity) string {
	sum := sha256.Sum256([]byte(lengthPrefixed(i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation)))
	return fmt.Sprintf("tr:%x", sum)
}

// CanonicalTime is the single timestamp spelling used for hashing: UTC,
// microsecond precision (the storage precision), empty when null.
func CanonicalTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000Z")
}

func strOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// TerminalCanonicalInput is the exact byte string hashed for record_hash.
// Length-prefixed fields in a fixed order avoid any JSON canonicalization
// difference between Go and Python.
func TerminalCanonicalInput(r TerminalRecord) string {
	failure, commandID, actorID := "", "", ""
	if r.FailureClass != nil {
		failure = string(*r.FailureClass)
	}
	if r.CommandRef != nil {
		commandID, actorID = r.CommandRef.CommandID, r.CommandRef.ActorID
	}
	terminalAt, recordedAt := r.TerminalAt, r.RecordedAt
	return lengthPrefixed(
		TerminalSchema,
		r.Identity.TenantID, r.Identity.BusinessSessionID, r.Identity.RuntimeSessionID, r.Identity.Generation,
		string(r.TerminalPhase), string(r.ReasonCode), failure, string(r.BusinessOutcome), string(r.Source),
		commandID, actorID,
		strconv.FormatUint(r.TerminalSequence, 10), strconv.FormatBool(r.FirstAIBroadcast), strOrEmpty(r.FirstPlayableEvidenceID),
		CanonicalTime(r.StopRequestedAt), CanonicalTime(r.ClosingStartedAt), CanonicalTime(r.EndingStartedAt),
		CanonicalTime(&terminalAt), CanonicalTime(&recordedAt),
	)
}

func TerminalRecordHash(r TerminalRecord) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(TerminalCanonicalInput(r))))
}

// Seal fills the derived identity fields.
func (r TerminalRecord) Seal() TerminalRecord {
	r.TerminalRecordID = TerminalRecordID(r.Identity)
	r.RecordHash = TerminalRecordHash(r)
	return r
}

func fieldErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidTerminalRecord, fmt.Sprintf(format, args...))
}

func checkLen(name, v string, max int) error {
	if len(v) > max {
		return fieldErr("%s exceeds %d bytes", name, max)
	}
	return nil
}

// ValidateTerminalRecord checks shape, enums, length limits, the reason/phase/
// outcome matrix and that the derived id and hash match. It is pure.
func ValidateTerminalRecord(r TerminalRecord) error {
	if !r.Identity.Valid() {
		return fieldErr("incomplete identity")
	}
	for name, v := range map[string]string{"tenant_id": r.Identity.TenantID, "business_session_id": r.Identity.BusinessSessionID,
		"runtime_session_id": r.Identity.RuntimeSessionID, "generation": r.Identity.Generation} {
		if err := checkLen(name, v, maxTerminalField); err != nil {
			return err
		}
	}
	switch r.TerminalPhase {
	case Ended:
		switch r.ReasonCode {
		case ReasonNormalEnd, ReasonMerchantEmergencyEnd, ReasonEntitlementExhausted:
			if r.BusinessOutcome != OutcomeEnded {
				return fieldErr("%s maps to ENDED", r.ReasonCode)
			}
		case ReasonPreLiveCancel:
			if r.BusinessOutcome != OutcomeCanceled {
				return fieldErr("pre_live_cancel maps to CANCELED")
			}
			if r.FirstAIBroadcast {
				return fieldErr("pre_live_cancel is not allowed after the first AI broadcast")
			}
		default:
			return fieldErr("ended requires an end reason")
		}
		if r.FailureClass != nil {
			return fieldErr("failure_class is for failed only")
		}
	case Failed:
		if r.ReasonCode != ReasonExecutionFailed || r.BusinessOutcome != OutcomeFailed {
			return fieldErr("failed requires execution_failed and FAILED")
		}
		if r.FailureClass == nil {
			return fieldErr("failed requires failure_class")
		}
		switch *r.FailureClass {
		case FailureRuntimeLost, FailureRuntimeError, FailurePlatformFailed, FailureMediaFailed,
			FailureCleanupFailed, FailureSafetyFailed, FailureControlLost:
		default:
			return fieldErr("unknown failure_class")
		}
	default:
		return fieldErr("terminal_phase must be ended or failed")
	}
	switch r.Source {
	case SourceRuntime, SourceAPISupervisor:
	case SourceMerchantCommand:
		if r.CommandRef == nil {
			return fieldErr("merchant_command requires command_ref")
		}
	default:
		return fieldErr("unknown source")
	}
	if r.CommandRef != nil {
		if strings.TrimSpace(r.CommandRef.CommandID) == "" || strings.TrimSpace(r.CommandRef.ActorID) == "" {
			return fieldErr("command_ref needs command_id and actor_id")
		}
		if err := checkLen("command_id", r.CommandRef.CommandID, maxTerminalField); err != nil {
			return err
		}
		if err := checkLen("actor_id", r.CommandRef.ActorID, maxTerminalField); err != nil {
			return err
		}
	}
	if r.FirstPlayableEvidenceID != nil {
		if err := checkLen("first_playable_evidence_id", *r.FirstPlayableEvidenceID, maxTerminalField); err != nil {
			return err
		}
	}
	if r.TerminalAt.IsZero() || r.RecordedAt.IsZero() {
		return fieldErr("terminal_at and recorded_at are required")
	}
	if err := validateCleanup(r.Cleanup); err != nil {
		return err
	}
	for name, v := range map[string]*string{"usage_final_ref": r.EvidenceRefs.UsageFinalRef, "ledger_ref": r.EvidenceRefs.LedgerRef,
		"diagnostic_ref": r.EvidenceRefs.DiagnosticRef} {
		if v != nil {
			if err := checkLen(name, *v, maxTerminalRef); err != nil {
				return err
			}
		}
	}
	if r.TerminalRecordID != TerminalRecordID(r.Identity) {
		return fieldErr("terminal_record_id does not match identity")
	}
	if r.RecordHash != TerminalRecordHash(r) {
		return fieldErr("record_hash does not match the canonical record")
	}
	return nil
}

func validateCleanup(c Cleanup) error {
	switch c.Status {
	case CleanupPending, CleanupSucceeded, CleanupRetrying, CleanupFailed:
	default:
		return fieldErr("unknown cleanup status")
	}
	if c.Attempts < 0 || c.Attempts > 1_000_000 {
		return fieldErr("cleanup attempts out of range")
	}
	if c.LastErrorClass != nil {
		if err := checkLen("cleanup.last_error_class", *c.LastErrorClass, 64); err != nil {
			return err
		}
	}
	for name, v := range map[string]*string{"media": c.Refs.Media, "livekit_room": c.Refs.LiveKitRoom, "egress": c.Refs.Egress, "platform_live": c.Refs.PlatformLive} {
		if v != nil {
			if err := checkLen("cleanup.refs."+name, *v, maxTerminalRef); err != nil {
				return err
			}
		}
	}
	return nil
}

type TerminalAction string

const (
	TerminalCreate TerminalAction = "create"
	TerminalReplay TerminalAction = "replay"
	TerminalReject TerminalAction = "reject"
)

type TerminalAudit string

const (
	AuditNone                TerminalAudit = ""
	AuditConflictingTerminal TerminalAudit = "conflicting_terminal"
	AuditLateSuccess         TerminalAudit = "late_success"
	AuditLateFailure         TerminalAudit = "late_failure"
)

type TerminalDecision struct {
	Action TerminalAction
	Reason ReasonCode
	Audit  TerminalAudit
	// CleanupFailure marks a failure discovered after ENDED was recorded: it
	// only sets cleanup.status=failed and never rewrites the phase.
	CleanupFailure bool
}

// ReduceTerminal applies the C-TERMINAL-001 precedence to one identity
// (tenant, business session, generation). The first durable terminal wins;
// FAILED is never rewritten to ENDED; a late success cannot erase a failure;
// a later failure after ENDED becomes cleanup evidence only.
func ReduceTerminal(existing *TerminalRecord, incoming TerminalRecord) TerminalDecision {
	if existing == nil {
		return TerminalDecision{Action: TerminalCreate}
	}
	if existing.TerminalRecordID == incoming.TerminalRecordID && existing.RecordHash == incoming.RecordHash {
		return TerminalDecision{Action: TerminalReplay}
	}
	reject := TerminalDecision{Action: TerminalReject, Reason: ReasonAlreadyTerminal, Audit: AuditConflictingTerminal}
	switch {
	case existing.TerminalRecordID != incoming.TerminalRecordID:
	case existing.TerminalPhase == Failed && incoming.TerminalPhase == Ended:
		reject.Audit = AuditLateSuccess
	case existing.TerminalPhase == Ended && incoming.TerminalPhase == Failed:
		reject.Audit, reject.CleanupFailure = AuditLateFailure, true
	}
	return reject
}

func cleanupFinal(s CleanupStatus) bool { return s == CleanupSucceeded || s == CleanupFailed }

func cleanupRank(s CleanupStatus) int {
	switch s {
	case CleanupPending:
		return 0
	case CleanupRetrying:
		return 1
	}
	return 2
}

func fillRef(existing, incoming *string) *string {
	if existing != nil {
		return existing
	}
	return incoming
}

// ReduceCleanup follows the frozen monotonic cleanup amendment. Finals retain
// fill-only refs; succeeded may advance to failed, and failed cannot reopen.
func ReduceCleanup(existing, incoming Cleanup) (Cleanup, bool) {
	if incoming.Attempts < existing.Attempts {
		return existing, false
	}
	merged := existing
	if existing.Status != CleanupFailed && (existing.Status != CleanupSucceeded || incoming.Status == CleanupSucceeded || incoming.Status == CleanupFailed) {
		merged.Attempts = max(existing.Attempts, incoming.Attempts)
		if cleanupRank(incoming.Status) > cleanupRank(existing.Status) ||
			(existing.Status == CleanupSucceeded && incoming.Status == CleanupFailed) {
			merged.Status = incoming.Status
		}
		if existing.LastErrorClass == nil || (merged.Status == CleanupFailed && existing.Status != CleanupFailed) {
			if incoming.LastErrorClass != nil {
				merged.LastErrorClass = incoming.LastErrorClass
			}
		}
	}
	merged.Refs = CleanupRefs{
		Media:        fillRef(existing.Refs.Media, incoming.Refs.Media),
		LiveKitRoom:  fillRef(existing.Refs.LiveKitRoom, incoming.Refs.LiveKitRoom),
		Egress:       fillRef(existing.Refs.Egress, incoming.Refs.Egress),
		PlatformLive: fillRef(existing.Refs.PlatformLive, incoming.Refs.PlatformLive),
	}
	eq := func(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	changed := merged.Status != existing.Status || merged.Attempts != existing.Attempts ||
		!eq(merged.LastErrorClass, existing.LastErrorClass) || !eq(merged.Refs.Media, existing.Refs.Media) ||
		!eq(merged.Refs.LiveKitRoom, existing.Refs.LiveKitRoom) || !eq(merged.Refs.Egress, existing.Refs.Egress) ||
		!eq(merged.Refs.PlatformLive, existing.Refs.PlatformLive)
	return merged, changed
}

// ApplyLateFailure records a failure found after ENDED as cleanup evidence.
func ApplyLateFailure(existing Cleanup, class FailureClass) (Cleanup, bool) {
	if existing.Status == CleanupFailed {
		return existing, false
	}
	c := string(class)
	existing.Status, existing.LastErrorClass = CleanupFailed, &c
	return existing, true
}

// MergeEvidenceRefs only fills references that are still null.
func MergeEvidenceRefs(existing, incoming EvidenceRefs) (EvidenceRefs, bool) {
	merged := EvidenceRefs{
		LastExecutionSequence: existing.LastExecutionSequence,
		UsageFinalRef:         fillRef(existing.UsageFinalRef, incoming.UsageFinalRef),
		LedgerRef:             fillRef(existing.LedgerRef, incoming.LedgerRef),
		DiagnosticRef:         fillRef(existing.DiagnosticRef, incoming.DiagnosticRef),
	}
	if merged.LastExecutionSequence == nil || (incoming.LastExecutionSequence != nil && *incoming.LastExecutionSequence > *merged.LastExecutionSequence) {
		merged.LastExecutionSequence = incoming.LastExecutionSequence
	}
	return merged, !sameRefs(merged, existing)
}

func sameRefs(a, b EvidenceRefs) bool {
	eq := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	seq := (a.LastExecutionSequence == nil) == (b.LastExecutionSequence == nil) &&
		(a.LastExecutionSequence == nil || *a.LastExecutionSequence == *b.LastExecutionSequence)
	return seq && eq(a.UsageFinalRef, b.UsageFinalRef) && eq(a.LedgerRef, b.LedgerRef) && eq(a.DiagnosticRef, b.DiagnosticRef)
}
