package domain

import (
	"encoding/json"
	"reflect"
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

func TestPlaybackConfigFitAndCropSurviveStrictRequestDecoding(t *testing.T) {
	body := `{"artifact_id":"a","role":"background","playback_config":{"fit":{"mode":"cover","zoom":1.5,"focus_x_pct":20,"focus_y_pct":80}}}`
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	var req AttachAssetRequest
	if err := decoder.Decode(&req); err != nil {
		t.Fatalf("strict decode fit: %v", err)
	}
	wantFit := &FrameFit{Mode: "cover", Zoom: 1.5, FocusXPct: new(20.0), FocusYPct: new(80.0)}
	if got := req.PlaybackConfig.Fit; !reflect.DeepEqual(got, wantFit) {
		t.Fatalf("fit = %+v, want %+v", got, wantFit)
	}

	body = `{"playback_config":{"layout":{"kind":"image","x_pct":50,"y_pct":50,"w_pct":40,"rotation_deg":0,"z":41,"crop":{"left_pct":10,"top_pct":0,"right_pct":5,"bottom_pct":20}}}}`
	decoder = json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	var update UpdateSessionAssetRequest
	if err := decoder.Decode(&update); err != nil {
		t.Fatalf("strict decode crop: %v", err)
	}
	wantCrop := StageCrop{LeftPct: 10, RightPct: 5, BottomPct: 20}
	if got := update.PlaybackConfig.Layout; got == nil || got.Crop == nil || *got.Crop != wantCrop {
		t.Fatalf("crop = %+v, want %+v", got, wantCrop)
	}
}

func TestPlaybackConfigFitDecodesMissingFocusAndExplicitZero(t *testing.T) {
	var config PlaybackConfig
	if err := json.Unmarshal([]byte(`{"fit":{"mode":"cover","zoom":1,"focus_y_pct":0}}`), &config); err != nil {
		t.Fatalf("decode playback config: %v", err)
	}
	fit := config.Fit
	if fit == nil || fit.FocusXPct != nil || fit.FocusYPct == nil || *fit.FocusYPct != 0 {
		t.Fatalf("fit = %+v, want missing x focus and explicit zero y focus", fit)
	}
}

func TestPlaybackConfigWithoutFitOrCropOmitsTheKeys(t *testing.T) {
	payload, err := json.Marshal(PlaybackConfig{Autoplay: true, Layout: &StageObject{XPct: 50, YPct: 50, WPct: 40}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "fit") || strings.Contains(string(payload), "crop") {
		t.Fatalf("payload = %s, want no fit or crop key", payload)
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
