package executioncontract

import (
	"strings"
	"testing"
	"time"
)

func supervisorIdentity() Identity {
	return Identity{TenantID: "11111111-1111-1111-1111-111111111111", BusinessSessionID: "22222222-2222-2222-2222-222222222222",
		RuntimeSessionID: "rt-1", Generation: "g1"}
}

func TestSupervisorCommandIDIsDeterministicAndScoped(t *testing.T) {
	id := supervisorIdentity()
	a := SupervisorCommandID(id, EmergencyEnd)
	if a != SupervisorCommandID(id, EmergencyEnd) {
		t.Fatal("the id must be deterministic")
	}
	if !strings.HasPrefix(a, "fsv:") || len(a) != 4+64 {
		t.Fatalf("unexpected id %q", a)
	}
	other := id
	other.Generation = "g2"
	if a == SupervisorCommandID(other, EmergencyEnd) {
		t.Fatal("another generation must not share the id")
	}
	if a == SupervisorCommandID(id, End) {
		t.Fatal("another command must not share the id")
	}
	if a == LiveCreditCommandID(id, EmergencyEnd) {
		t.Fatal("must not collide with the live credit id")
	}
}

func TestBuildSupervisorTerminalIsValidDeterministicAndHonest(t *testing.T) {
	at := time.Date(2026, 10, 3, 10, 0, 0, 123456789, time.UTC)
	seq := uint64(41)
	f := SupervisorFault{Identity: supervisorIdentity(), Class: FailureRuntimeLost, DetectedAt: at, LastSequence: &seq, FirstAIBroadcast: true}
	r := BuildSupervisorTerminal(f)
	if err := ValidateTerminalRecord(r); err != nil {
		t.Fatalf("a supervisor record must validate: %v", err)
	}
	if r.Source != SourceAPISupervisor || r.TerminalPhase != Failed || r.BusinessOutcome != OutcomeFailed || r.ReasonCode != ReasonExecutionFailed {
		t.Fatalf("unexpected core: %+v", r)
	}
	if r.TerminalSequence != 41 || r.EvidenceRefs.LastExecutionSequence == nil || *r.EvidenceRefs.LastExecutionSequence != 41 {
		t.Fatalf("the observed sequence must be carried: %+v", r)
	}
	if r.EvidenceRefs.DiagnosticRef == nil || *r.EvidenceRefs.DiagnosticRef != "sup:runtime_lost:2026-10-03T10:00:00Z" {
		t.Fatalf("diagnostic ref = %v", r.EvidenceRefs.DiagnosticRef)
	}
	if again := BuildSupervisorTerminal(f); again.RecordHash != r.RecordHash {
		t.Fatal("the same fault must hash identically (a retry replays)")
	}
	f.LastSequence = nil
	none := BuildSupervisorTerminal(f)
	if none.EvidenceRefs.LastExecutionSequence != nil || none.TerminalSequence != 0 {
		t.Fatalf("an unknown sequence must stay null, never fabricated: %+v", none)
	}
	if err := ValidateTerminalRecord(none); err != nil {
		t.Fatalf("unknown sequence must still validate: %v", err)
	}
}

func TestSupervisorFailureClassExcludesSafetyAndCleanup(t *testing.T) {
	for _, c := range []FailureClass{FailureRuntimeLost, FailureRuntimeError, FailurePlatformFailed, FailureMediaFailed, FailureControlLost} {
		if !SupervisorFailureClass(c) {
			t.Fatalf("%s must be decidable", c)
		}
	}
	for _, c := range []FailureClass{FailureSafetyFailed, FailureCleanupFailed, "bogus"} {
		if SupervisorFailureClass(c) {
			t.Fatalf("%s must not be decidable by the supervisor", c)
		}
	}
}

func TestSupervisorTerminalConflictsWithRuntimeEndedAndNeverRewritesIt(t *testing.T) {
	id := supervisorIdentity()
	ended := TerminalRecord{Identity: id, TerminalPhase: Ended, ReasonCode: ReasonNormalEnd, BusinessOutcome: OutcomeEnded, Source: SourceRuntime,
		TerminalAt: time.Now().UTC(), RecordedAt: time.Now().UTC(), Cleanup: Cleanup{Status: CleanupPending}}.Seal()
	sup := BuildSupervisorTerminal(SupervisorFault{Identity: id, Class: FailureRuntimeLost, DetectedAt: time.Now()})
	d := ReduceTerminal(&ended, sup)
	if d.Action != TerminalReject || !d.CleanupFailure {
		t.Fatalf("a supervisor failure after ENDED is cleanup evidence only: %+v", d)
	}
	d = ReduceTerminal(&sup, ended)
	if d.Action != TerminalReject || d.Audit != AuditLateSuccess {
		t.Fatalf("a late success after a supervisor FAILED is rejected as late evidence: %+v", d)
	}
}
