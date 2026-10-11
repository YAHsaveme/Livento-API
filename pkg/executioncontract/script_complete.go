package executioncontract

import (
	"crypto/sha256"
	"fmt"
)

// SystemScriptCompleteActor is the principal of the End the platform sends when the AI host has
// spoken the last approved unit (the closing). Like SystemFailureSupervisorActor it carries no
// reason code: the Runtime records it as an ordinary normal_end, so the live ends cleanly instead
// of waiting for a person to press End (or for the media watchdog to fail it).
const SystemScriptCompleteActor = "system:script-complete"

// ScriptCompleteCommandID is the deterministic id of that End for one execution:
// "scc:" + hex(SHA-256(L(identity...) L("script_complete") L("end"))). A restart, a second replica
// or a repeated closing event derives the same id, so the command is applied once.
func ScriptCompleteCommandID(i Identity) string {
	return fmt.Sprintf("scc:%x", sha256.Sum256([]byte(lengthPrefixed(
		i.TenantID, i.BusinessSessionID, i.RuntimeSessionID, i.Generation, "script_complete", string(End)))))
}
