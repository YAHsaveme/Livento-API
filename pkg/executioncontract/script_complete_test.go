package executioncontract

import (
	"strings"
	"testing"
)

func TestScriptCompleteCommandIDIsDeterministicAndScoped(t *testing.T) {
	id := supervisorIdentity()
	a := ScriptCompleteCommandID(id)
	if a != ScriptCompleteCommandID(id) {
		t.Fatal("the id must be deterministic")
	}
	if !strings.HasPrefix(a, "scc:") || len(a) != 4+64 {
		t.Fatalf("unexpected id %q", a)
	}
	other := id
	other.Generation = "g2"
	if a == ScriptCompleteCommandID(other) {
		t.Fatal("another generation must not share the id")
	}
	if a == SupervisorCommandID(id, End) || a == LiveCreditCommandID(id, End) {
		t.Fatal("must not collide with the supervisor or live credit ids")
	}
}
