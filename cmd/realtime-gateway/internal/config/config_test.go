package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadKafkaReadyTimeout(t *testing.T) {
	t.Setenv("REALTIME_KAFKA_READY_TIMEOUT", "750ms")

	if got := Load().KafkaReadyTimeout; got != 750*time.Millisecond {
		t.Fatalf("KafkaReadyTimeout = %s, want 750ms", got)
	}
}

func TestLoadKafkaReadyTimeoutRejectsNonPositiveValue(t *testing.T) {
	t.Setenv("REALTIME_KAFKA_READY_TIMEOUT", "-1s")

	if got := Load().KafkaReadyTimeout; got != 2*time.Second {
		t.Fatalf("KafkaReadyTimeout = %s, want default 2s", got)
	}
}

func TestEffectiveKafkaGroupIDShared(t *testing.T) {
	cfg := Config{
		KafkaGroupID:    "realtime-gateway",
		KafkaGroupScope: KafkaGroupScopeShared,
		InstanceID:      "realtime-gateway-abc123",
	}

	if got := cfg.EffectiveKafkaGroupID(); got != "realtime-gateway" {
		t.Fatalf("group ID = %q, want %q", got, "realtime-gateway")
	}
}

func TestEffectiveKafkaGroupIDPerInstance(t *testing.T) {
	cfg := Config{
		KafkaGroupID:    "realtime-gateway",
		KafkaGroupScope: KafkaGroupScopeInstance,
		InstanceID:      "realtime/gateway 7",
	}

	if got := cfg.EffectiveKafkaGroupID(); got != "realtime-gateway-realtime-gateway-7" {
		t.Fatalf("group ID = %q", got)
	}
	if !cfg.UsesInstanceKafkaGroup() {
		t.Fatal("instance-scoped group was not detected")
	}
}

func TestEffectiveKafkaGroupIDIsBounded(t *testing.T) {
	cfg := Config{
		KafkaGroupID:    strings.Repeat("base", 80),
		KafkaGroupScope: KafkaGroupScopeInstance,
		InstanceID:      strings.Repeat("pod", 80),
	}

	groupID := cfg.EffectiveKafkaGroupID()
	if got := len(groupID); got > maxKafkaGroupIDLength {
		t.Fatalf("group ID length = %d, max = %d", got, maxKafkaGroupIDLength)
	}
	if wantSuffix := strings.Repeat("pod", 80)[:maxKafkaGroupIDLength/2]; !strings.HasSuffix(groupID, wantSuffix) {
		t.Fatalf("group ID %q does not preserve instance suffix %q", groupID, wantSuffix)
	}
}
