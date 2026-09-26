package executioncontract

import (
	"testing"
	"time"
)

func TestEvidenceGenerationSequenceAndTerminal(t *testing.T) {
	id := Identity{TenantID: "tenant", BusinessSessionID: "business", RuntimeSessionID: "runtime", Generation: "attempt-1"}
	state := State{Identity: id, Phase: Preparing}
	ready := Evidence{Identity: id, Sequence: 1, Kind: RuntimeReady, Phase: Ready}
	if _, err := Apply(state, Evidence{Identity: id, Sequence: 1, Kind: FirstAIBroadcast, Phase: Warming}); err == nil {
		t.Fatal("broadcast accepted before readiness")
	}
	var err error
	state, err = Apply(state, ready)
	if err != nil || !state.RuntimeReady || state.FirstBroadcast {
		t.Fatalf("ready must not imply broadcast: %+v %v", state, err)
	}
	if _, err = Apply(state, ready); err == nil {
		t.Fatal("duplicate sequence accepted")
	}
	stale := ready
	stale.Generation = "attempt-0"
	stale.Sequence = 2
	if _, err = Apply(state, stale); err == nil {
		t.Fatal("old generation accepted")
	}
	media := &MediaReadiness{ReadinessID: "r", DestinationID: "d", SourceID: "s", MediaReady: true, PlatformReady: true}
	state.StartCommandID, state.OpeningTurnID, state.MediaReadiness = "start", "opening", media
	state, err = Apply(state, Evidence{Identity: id, Sequence: 2, Kind: FirstAIBroadcast, Phase: Warming, MediaReadiness: media, OpeningTurnID: "opening", MediaUtteranceID: "u", MediaEvidenceID: "e"})
	if err != nil || !state.FirstBroadcast {
		t.Fatalf("first broadcast missing: %+v %v", state, err)
	}
	if _, err = Apply(state, Evidence{Identity: id, Sequence: 3, Kind: PhaseChanged, Phase: Ready}); err == nil {
		t.Fatal("backwards phase accepted")
	}
	state, err = Apply(state, Evidence{Identity: id, Sequence: 3, Kind: PhaseChanged, Phase: Ending})
	if err != nil {
		t.Fatal(err)
	}
	state, err = Apply(state, Evidence{Identity: id, Sequence: 4, Kind: Terminal, Phase: Failed, ReasonCode: ReasonExecutionFailed})
	if err != nil || state.TerminalReason != ReasonExecutionFailed {
		t.Fatalf("failure missing: %+v %v", state, err)
	}
	if _, err = Apply(state, Evidence{Identity: id, Sequence: 5, Kind: Terminal, Phase: Ended, ReasonCode: ReasonNormalEnd}); err == nil {
		t.Fatal("late success erased failure")
	}
	next := State{Identity: Identity{TenantID: "tenant", BusinessSessionID: "business", RuntimeSessionID: "runtime-2", Generation: "attempt-2"}, Phase: Preparing}
	if _, err = Apply(next, ready); err == nil {
		t.Fatal("previous execution crossed generation")
	}
}

func TestTerminalReasonAndCommandCapabilities(t *testing.T) {
	if phase, ok := LegacyRuntimePhaseHint("active"); !ok || phase != Preparing {
		t.Fatal("active cannot imply READY")
	}
	if _, ok := LegacyRuntimePhaseHint("stopped"); ok {
		t.Fatal("stopped cannot imply durable ENDED")
	}
	id := Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	for _, reason := range []ReasonCode{ReasonNormalEnd, ReasonMerchantEmergencyEnd} {
		state := State{Identity: id, Phase: Ending, RuntimeReady: true}
		ended, err := Apply(state, Evidence{Identity: id, Sequence: 1, Kind: Terminal, Phase: Ended, ReasonCode: reason})
		if err != nil || ended.TerminalReason != reason {
			t.Fatalf("%s: %+v %v", reason, ended, err)
		}
	}
	state := State{Identity: id, Phase: Ready, RuntimeReady: true}
	req := CommandRequest{Identity: id, CommandID: "cmd-1", Command: Interrupt, ActorID: "operator", RequestedAt: time.Now()}
	if got := ValidateCommand(state, req, Capabilities{Version: Version}); got != ReasonUnsupportedCapability {
		t.Fatalf("got %s", got)
	}
	if got := ValidateCommand(state, req, Capabilities{Version: Version, Available: []string{"command.interrupt"}}); got != "" {
		t.Fatalf("got %s", got)
	}
	req.Command = "unknown"
	if got := ValidateCommand(state, req, Capabilities{Version: Version}); got != ReasonRejectedCommand {
		t.Fatalf("got %s", got)
	}
	req.Command = Interrupt
	req.Generation = "old"
	if got := ValidateCommand(state, req, Capabilities{Version: Version}); got != ReasonStaleGeneration {
		t.Fatalf("got %s", got)
	}
	state.Phase = Ended
	req.Generation = "g"
	if got := ValidateCommand(state, req, Capabilities{Version: Version}); got != ReasonAlreadyTerminal {
		t.Fatalf("got %s", got)
	}
}
