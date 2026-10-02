package executioncontract

import (
	"encoding/json"
	"os"
	"testing"
)

// The same bytes are tested by the Runtime, so both sides agree on the
// C-RESCUE-CMD-001 outcome shape.
func TestRescueCommandSharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/rescue_command_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version   string             `json:"version"`
		Effects   map[Command]string `json:"effects"`
		Outcomes  []CommandOutcome   `json:"outcomes"`
		HeldState State              `json:"held_state"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != Version || len(fixture.Effects) != len(RescueEffects) {
		t.Fatalf("fixture vocabulary drift: %+v", fixture.Effects)
	}
	for command, effect := range RescueEffects {
		if fixture.Effects[command] != effect {
			t.Fatalf("%s effect drift: %q", command, fixture.Effects[command])
		}
	}
	for _, outcome := range fixture.Outcomes {
		if !RescueCommand(outcome.Command) || !outcome.Identity.Valid() || outcome.CommandID == "" {
			t.Fatalf("invalid outcome %+v", outcome)
		}
		switch outcome.Status {
		case "applied":
			if outcome.Effect != RescueEffects[outcome.Command] || outcome.Sequence == 0 || outcome.Held == nil {
				t.Fatalf("applied outcome without matching effect/sequence/held: %+v", outcome)
			}
		case "rejected":
			if outcome.Effect != "" || outcome.ReasonCode == "" {
				t.Fatalf("rejected outcome carries effect or no reason: %+v", outcome)
			}
		default:
			t.Fatalf("rescue outcome must be applied or rejected: %+v", outcome)
		}
	}
	hold := fixture.HeldState.Hold
	if hold == nil || !hold.Held || hold.HoldCommandID == "" || hold.HeldAt == nil || fixture.HeldState.Phase != Selling {
		t.Fatalf("held state is an orthogonal flag on a selling phase: %+v", fixture.HeldState)
	}
}
