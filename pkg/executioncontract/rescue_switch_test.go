package executioncontract

import (
	"testing"
	"time"
)

func TestValidateProbeTimingOrder(t *testing.T) {
	ok := func(a, b, c time.Duration) bool { return ValidateProbeTiming(a, b, c) == nil }
	if !ok(DefaultAIRuntimeProbeTimeout, DefaultStreamProbeTimeout, DefaultUnreachableGrace) {
		t.Fatal("defaults must be valid")
	}
	for name, v := range map[string][3]time.Duration{
		"ai >= stream":    {12 * time.Second, 12 * time.Second, 2 * time.Minute},
		"stream >= grace": {8 * time.Second, 2 * time.Minute, 2 * time.Minute},
		"ai above stream": {30 * time.Second, 12 * time.Second, 2 * time.Minute},
		"zero ai":         {0, 12 * time.Second, 2 * time.Minute},
	} {
		if ok(v[0], v[1], v[2]) {
			t.Fatalf("%s must be rejected", name)
		}
	}
}

func TestProbeTimingFromEnvDefaultsAndOverrides(t *testing.T) {
	t.Setenv("AI_RUNTIME_PROBE_TIMEOUT", "garbage")
	t.Setenv("STREAM_EXECUTION_PROBE_TIMEOUT", "20s")
	t.Setenv("STREAM_EXECUTION_UNREACHABLE_GRACE", "")
	ai, stream, grace := ProbeTimingFromEnv()
	if ai != DefaultAIRuntimeProbeTimeout || stream != 20*time.Second || grace != DefaultUnreachableGrace {
		t.Fatalf("%s %s %s", ai, stream, grace)
	}
}
