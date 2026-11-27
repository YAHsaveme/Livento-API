package repository

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func TestDecodeStoredPlaybackConfigDefaultsMissingFocus(t *testing.T) {
	tests := []struct {
		name string
		body string
		want *domain.FrameFit
	}{
		{name: "omitted fit", body: `{}`},
		{
			name: "missing both",
			body: `{"fit":{"mode":"contain","zoom":2}}`,
			want: &domain.FrameFit{Mode: "contain", Zoom: 2, FocusXPct: new(50.0), FocusYPct: new(50.0)},
		},
		{
			name: "null y and explicit zero x",
			body: `{"fit":{"mode":"cover","zoom":1,"focus_x_pct":0,"focus_y_pct":null}}`,
			want: &domain.FrameFit{Mode: "cover", Zoom: 1, FocusXPct: new(0.0), FocusYPct: new(50.0)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg domain.PlaybackConfig
			if err := decodeStoredPlaybackConfig([]byte(tt.body), &cfg); err != nil {
				t.Fatalf("decode stored playback config: %v", err)
			}
			if !reflect.DeepEqual(cfg.Fit, tt.want) {
				t.Fatalf("fit = %+v, want %+v", cfg.Fit, tt.want)
			}
		})
	}
}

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
