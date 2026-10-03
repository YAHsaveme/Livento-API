package executioncontract

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestApplyAcceptsEntitlementExhaustedAsEndedReason(t *testing.T) {
	id := Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	current := State{Identity: id, Phase: Ending, Sequence: 4}
	for reason, ok := range map[ReasonCode]bool{ReasonEntitlementExhausted: true, ReasonNormalEnd: true, ReasonMerchantEmergencyEnd: true, ReasonExecutionFailed: false, "other": false} {
		next, err := Apply(current, Evidence{Identity: id, Sequence: 5, Kind: Terminal, Phase: Ended, ReasonCode: reason, OccurredAt: time.Now()})
		if (err == nil) != ok {
			t.Fatalf("reason %q: err=%v", reason, err)
		}
		if ok && next.TerminalReason != reason {
			t.Fatalf("terminal reason %q", next.TerminalReason)
		}
	}
	if !ExecutionEndingReasons[ReasonEntitlementExhausted] {
		t.Fatal("entitlement_exhausted must be an execution ending reason")
	}
}

func TestEndReasonOnlyForTheSystemActorOnEndCommands(t *testing.T) {
	id := Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	cases := []struct {
		command Command
		actor   string
		reason  ReasonCode
		valid   bool
	}{
		{End, SystemLiveCreditsActor, ReasonEntitlementExhausted, true},
		{EmergencyEnd, SystemLiveCreditsActor, ReasonEntitlementExhausted, true},
		{End, "owner-1", ReasonEntitlementExhausted, false},
		{Hold, SystemLiveCreditsActor, ReasonEntitlementExhausted, false},
		{End, SystemLiveCreditsActor, ReasonNormalEnd, false},
		{End, "owner-1", "", true},
	}
	for _, c := range cases {
		req := CommandRequest{Identity: id, CommandID: "c", Command: c.command, ActorID: c.actor, EndReason: c.reason}
		if req.ValidEndReason() != c.valid {
			t.Fatalf("%+v: valid=%v", c, !c.valid)
		}
	}
}

func TestAbsentReasonLeavesTheWireUnchanged(t *testing.T) {
	raw, _ := json.Marshal(CommandRequest{Command: End, ActorID: "owner"})
	if strings.Contains(string(raw), "reason_code") {
		t.Fatalf("absent reason must not appear on the wire: %s", raw)
	}
	var outcome CommandOutcome
	if err := json.Unmarshal([]byte(`{"status":"applied","reason_code":"applied_command","end_reason":"entitlement_exhausted"}`), &outcome); err != nil ||
		outcome.ReasonCode != ReasonAppliedCommand || outcome.AppliedEndReason != ReasonEntitlementExhausted {
		t.Fatalf("outcome decode: %+v %v", outcome, err)
	}
}

func TestLiveCreditCommandIDIsDeterministicAndPerCommand(t *testing.T) {
	a := Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	b := a
	b.Generation = "g2"
	if LiveCreditCommandID(a, End) != LiveCreditCommandID(a, End) || LiveCreditCommandID(a, End) == LiveCreditCommandID(b, End) ||
		LiveCreditCommandID(a, End) == LiveCreditCommandID(a, EmergencyEnd) {
		t.Fatal("command id must be stable per identity and distinct per generation and command")
	}
	if LiveCreditCommandIDAttempt(a, End, 0) != LiveCreditCommandID(a, End) || LiveCreditCommandIDAttempt(a, End, 1) == LiveCreditCommandID(a, End) ||
		LiveCreditCommandIDAttempt(a, End, 1) != LiveCreditCommandIDAttempt(a, End, 1) || LiveCreditCommandIDAttempt(a, End, 1) == LiveCreditCommandIDAttempt(a, End, 2) {
		t.Fatal("attempt 0 is canonical; later attempts are stable and distinct")
	}
	// Length-prefixed: delimiters inside an id cannot collide two identities.
	c, d := a, a
	c.TenantID, c.BusinessSessionID = "t:1", "b"
	d.TenantID, d.BusinessSessionID = "t", "1:b"
	if LiveCreditCommandID(c, End) == LiveCreditCommandID(d, End) {
		t.Fatal("ambiguous encoding")
	}
}
