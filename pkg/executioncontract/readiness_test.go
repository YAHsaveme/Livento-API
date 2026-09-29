package executioncontract

import "testing"

func TestBoundGenerationRequiresBindingForTheCurrentGeneration(t *testing.T) {
	bound := func() map[string]any {
		return map[string]any{
			"execution_contract":   Version,
			"execution_generation": "gen-1",
			MerchantBindingKey:     map[string]any{"generation": "gen-1", "runtime_session_id": "rt-1"},
		}
	}
	if generation, ok := BoundGeneration("gen-1", "active", "rt-1", bound()); !ok || generation != "gen-1" {
		t.Fatalf("current bound generation rejected: %q %v", generation, ok)
	}
	for name, tc := range map[string]struct {
		rowID, status, runtimeID string
		mutate                   func(map[string]any)
	}{
		"unbound": {"gen-1", "active", "rt-1", func(m map[string]any) { delete(m, MerchantBindingKey) }},
		"stale binding": {"gen-1", "active", "rt-1", func(m map[string]any) {
			m[MerchantBindingKey] = map[string]any{"generation": "gen-0", "runtime_session_id": "rt-1"}
		}},
		"other runtime": {"gen-1", "active", "rt-1", func(m map[string]any) {
			m[MerchantBindingKey] = map[string]any{"generation": "gen-1", "runtime_session_id": "rt-0"}
		}},
		"forged generation":   {"gen-2", "active", "rt-1", func(map[string]any) {}},
		"legacy runtime":      {"gen-1", "active", "rt-1", func(m map[string]any) { delete(m, "execution_contract") }},
		"stopped runtime":     {"gen-1", "stopped", "rt-1", func(map[string]any) {}},
		"no runtime session":  {"gen-1", "active", "", func(map[string]any) {}},
		"no runtime row":      {"", "", "", func(map[string]any) {}},
		"non-string evidence": {"gen-1", "active", "rt-1", func(m map[string]any) { m[MerchantBindingKey] = "gen-1" }},
	} {
		metadata := bound()
		tc.mutate(metadata)
		if _, ok := BoundGeneration(tc.rowID, tc.status, tc.runtimeID, metadata); ok {
			t.Errorf("%s: accepted as readiness evidence", name)
		}
	}
}
