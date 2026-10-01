package executioncontract

import (
	"fmt"
	"os"
	"strings"
	"time"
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

// Runtime-session metadata keys carrying API-held execution liveness evidence.
// ai-connector writes them from its own Runtime reads; stream-service reads them
// under the row lock. They are never client-supplied.
const (
	// MetaTerminalPhase is "failed" or "ended" once the Runtime reported that
	// terminal execution phase for the current generation.
	MetaTerminalPhase = "execution_terminal_phase"
	// MetaUnreachableSince is an RFC3339 time: the first failed Runtime read
	// (session not found or Runtime unavailable) since the last successful one.
	// Empty means reachable.
	MetaUnreachableSince = "execution_unreachable_since"
	// Generation scoping: evidence is ignored unless its generation equals the
	// current one, so a restarted execution never inherits "dead".
	MetaUnreachableGeneration = "execution_unreachable_generation"
	MetaTerminalGeneration    = "execution_terminal_generation"
	// MetaFailedNotified holds the generation whose failed phase stream-service
	// acknowledged; the notification is retried on later reads until it is set.
	MetaFailedNotified = "execution_failed_notified"
)

// Probe timing defaults. The order AIRuntimeProbeTimeout < StreamProbeTimeout <
// UnreachableGrace must hold so a probe classification reaches stream-service
// before it gives up and the grace is longer than one probe.
const (
	DefaultAIRuntimeProbeTimeout = 8 * time.Second  // AI_RUNTIME_PROBE_TIMEOUT (ai-connector)
	DefaultStreamProbeTimeout    = 12 * time.Second // STREAM_EXECUTION_PROBE_TIMEOUT (stream-service)
	DefaultUnreachableGrace      = 2 * time.Minute  // STREAM_EXECUTION_UNREACHABLE_GRACE (stream-service)
)

func envDuration(name string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(name))); err == nil && d > 0 {
		return d
	}
	return def
}

// ProbeTimingFromEnv reads the three durations with the safe defaults.
func ProbeTimingFromEnv() (aiProbe, streamProbe, grace time.Duration) {
	return envDuration("AI_RUNTIME_PROBE_TIMEOUT", DefaultAIRuntimeProbeTimeout),
		envDuration("STREAM_EXECUTION_PROBE_TIMEOUT", DefaultStreamProbeTimeout),
		envDuration("STREAM_EXECUTION_UNREACHABLE_GRACE", DefaultUnreachableGrace)
}

// ValidateProbeTiming enforces AI_RUNTIME_PROBE_TIMEOUT < STREAM_EXECUTION_PROBE_TIMEOUT
// < STREAM_EXECUTION_UNREACHABLE_GRACE. Services exit on a violation (the repo
// convention for configuration errors) when the rescue switch is on.
func ValidateProbeTiming(aiProbe, streamProbe, grace time.Duration) error {
	if aiProbe <= 0 || !(aiProbe < streamProbe && streamProbe < grace) {
		return fmt.Errorf("probe timing must satisfy AI_RUNTIME_PROBE_TIMEOUT (%s) < STREAM_EXECUTION_PROBE_TIMEOUT (%s) < STREAM_EXECUTION_UNREACHABLE_GRACE (%s)", aiProbe, streamProbe, grace)
	}
	return nil
}
