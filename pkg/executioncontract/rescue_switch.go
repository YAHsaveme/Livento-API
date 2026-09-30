package executioncontract

import (
	"os"
	"strings"
)

// RescueSwitchEnv is the single activation switch for P0 rescue commands. The
// Runtime advertises command.* only when it is on; the API-side P0 rescue
// routing (legacy interrupt/stop guard, business-pause rejection, P0
// emergency stop) uses the same switch and is off by default.
const RescueSwitchEnv = "LIVENTO_P0_RESCUE_COMMANDS"

func RescueCommandsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(RescueSwitchEnv))) {
	case "1", "true", "yes":
		return true
	}
	return false
}
