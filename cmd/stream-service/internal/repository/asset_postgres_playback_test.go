package repository

import (
	"encoding/json"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func TestMarshalPlaybackConfigKeepsALayoutOnlyConfig(t *testing.T) {
	layout := domain.StageObject{Kind: "overlay", XPct: 50, YPct: 50, WPct: 40, Z: 1}
	raw, err := marshalPlaybackConfig(domain.PlaybackConfig{Layout: &layout})
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.PlaybackConfig
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Layout == nil || *decoded.Layout != layout {
		t.Fatalf("decoded layout = %+v from %s, want %+v", decoded.Layout, raw, layout)
	}
}

func TestMarshalPlaybackConfigStillStoresAnEmptyConfigAsEmptyObject(t *testing.T) {
	raw, err := marshalPlaybackConfig(domain.PlaybackConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("raw = %s, want {}", raw)
	}
}
