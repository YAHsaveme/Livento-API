package executioncontract

import (
	"strings"
	"testing"
)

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

func TestMediaReadyGenerationRequiresCurrentRecordedMedia(t *testing.T) {
	meta := func(media any) map[string]any {
		m := map[string]any{"execution_contract": Version, "execution_generation": "g1",
			MerchantBindingKey: map[string]any{"generation": "g1", "runtime_session_id": "rt"}}
		if media != nil {
			m[MediaReadinessKey] = media
		}
		return m
	}
	good := map[string]any{"generation": "g1", "runtime_session_id": "rt", "readiness_id": "mr:x"}
	if g, ok := MediaReadyGeneration("g1", "active", "rt", meta(good)); !ok || g != "g1" {
		t.Fatal("recorded media readiness rejected")
	}
	for name, m := range map[string]map[string]any{
		"absent":     meta(nil),
		"stale":      meta(map[string]any{"generation": "g0", "runtime_session_id": "rt", "readiness_id": "mr:x"}),
		"wrong rt":   meta(map[string]any{"generation": "g1", "runtime_session_id": "other", "readiness_id": "mr:x"}),
		"no id":      meta(map[string]any{"generation": "g1", "runtime_session_id": "rt"}),
		"no binding": {MediaReadinessKey: good},
	} {
		if _, ok := MediaReadyGeneration("g1", "active", "rt", m); ok {
			t.Errorf("%s accepted", name)
		}
	}
	if _, ok := MediaReadyGeneration("g1", "stopping", "rt", meta(good)); ok {
		t.Error("inactive row accepted")
	}
}

func TestMediaIdentifiersAreLengthPrefixedAndDeterministic(t *testing.T) {
	id := Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	if MediaReadinessID(id, "e", "d") != MediaReadinessID(id, "e", "d") {
		t.Fatal("not deterministic")
	}
	if MediaReadinessID(id, "ab", "c") == MediaReadinessID(id, "a", "bc") {
		t.Fatal("delimiter collision")
	}
	if MediaEvidenceID(id, "e", "turn", "utt") == MediaEvidenceID(id, "e", "turn", "utt2") {
		t.Fatal("utterance not bound")
	}
	if !strings.HasPrefix(MediaReadinessID(id, "e", "d"), "mr:") || !strings.HasPrefix(MediaEvidenceID(id, "e", "t", "u"), "me:") {
		t.Fatal("prefixes")
	}
}
