package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSessionAllowsAssetChanges(t *testing.T) {
	tests := []struct {
		status StreamStatus
		want   bool
	}{
		{status: StatusDraft, want: true},
		{status: StatusScheduled, want: true},
		{status: StatusPreparing, want: true},
		{status: StatusReady, want: true},
		{status: StatusLive, want: true},
		{status: StatusPaused, want: true},
		{status: StatusEnding, want: false},
		{status: StatusEnded, want: false},
		{status: StatusCanceled, want: false},
		{status: StatusFailed, want: false},
	}

	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			if got := SessionAllowsAssetChanges(tt.status); got != tt.want {
				t.Fatalf("SessionAllowsAssetChanges(%s) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

func TestSessionAssetRoleValid(t *testing.T) {
	if !RolePrimaryVideo.Valid() {
		t.Fatal("primary_video should be valid")
	}
	if Role("invalid").Valid() {
		t.Fatal("invalid role should not be valid")
	}
}

func TestPlaybackConfigJSONPreservesDisabledLoopAndAutoplay(t *testing.T) {
	payload, err := json.Marshal(PlaybackConfig{Loop: false, Autoplay: false})
	if err != nil {
		t.Fatalf("marshal playback config: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode playback config: %v", err)
	}
	for _, field := range []string{"loop", "autoplay"} {
		value, exists := decoded[field]
		if !exists || value != false {
			t.Errorf("%s = %#v, exists=%v; want explicit false", field, value, exists)
		}
	}
}

type Role = SessionAssetRole

func TestPlaybackConfigLayoutSurvivesStrictRequestDecoding(t *testing.T) {
	body := `{"artifact_id":"a","role":"overlay","playback_config":{"layout":{"kind":"sticker","x_pct":10,"y_pct":20,"w_pct":30,"rotation_deg":-5,"z":3}}}`
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	var req AttachAssetRequest
	if err := decoder.Decode(&req); err != nil {
		t.Fatalf("strict decode: %v", err)
	}
	want := StageObject{Kind: "sticker", XPct: 10, YPct: 20, WPct: 30, RotationDeg: -5, Z: 3}
	if got := req.PlaybackConfig.Layout; got == nil || *got != want {
		t.Fatalf("layout = %+v, want %+v", got, want)
	}
}

func TestPlaybackConfigWithoutLayoutOmitsTheKey(t *testing.T) {
	payload, err := json.Marshal(PlaybackConfig{Autoplay: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "layout") {
		t.Fatalf("payload = %s, want no layout key", payload)
	}
}
