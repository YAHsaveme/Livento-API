package httpdelivery

import "testing"

func TestRuntimeCallbackGenerationFence(t *testing.T) {
	if !validRuntimeGeneration(nil, "") {
		t.Fatal("legacy callback changed")
	}
	metadata := map[string]any{"p0_execution_contract": "p0.execution.v1"}
	if validRuntimeGeneration(metadata, "old") {
		t.Fatal("unbound P0 generation accepted")
	}
	metadata["execution_generation"] = "current"
	if validRuntimeGeneration(metadata, "old") || validRuntimeGeneration(metadata, "") {
		t.Fatal("stale P0 callback accepted")
	}
	if !validRuntimeGeneration(metadata, "current") {
		t.Fatal("current P0 callback rejected")
	}
}
