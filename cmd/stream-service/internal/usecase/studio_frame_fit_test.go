package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func goodFit() domain.FrameFit {
	return domain.FrameFit{Mode: "cover", Zoom: 1, FocusXPct: new(50.0), FocusYPct: new(50.0)}
}

func fitWith(mutate func(*domain.FrameFit)) domain.FrameFit {
	f := goodFit()
	mutate(&f)
	return f
}

func TestValidatePlaybackConfigAcceptsFrameFit(t *testing.T) {
	for name, fit := range map[string]domain.FrameFit{
		"default cover":   goodFit(),
		"contain":         fitWith(func(f *domain.FrameFit) { f.Mode = "contain" }),
		"lower bounds":    {Mode: "cover", Zoom: 1, FocusXPct: new(0.0), FocusYPct: new(0.0)},
		"upper bounds":    {Mode: "contain", Zoom: 4, FocusXPct: new(100.0), FocusYPct: new(100.0)},
		"zoomed off-axis": {Mode: "cover", Zoom: 2.35, FocusXPct: new(12.5), FocusYPct: new(87.25)},
	} {
		t.Run(name, func(t *testing.T) {
			fit := fit
			if err := validatePlaybackConfig(domain.PlaybackConfig{Autoplay: true, Volume: 1, Fit: &fit}); err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
		})
	}
}

func TestValidatePlaybackConfigRejectsBadFrameFit(t *testing.T) {
	for name, fit := range map[string]domain.FrameFit{
		"empty mode":       fitWith(func(f *domain.FrameFit) { f.Mode = "" }),
		"unknown mode":     fitWith(func(f *domain.FrameFit) { f.Mode = "stretch" }),
		"mode is cased":    fitWith(func(f *domain.FrameFit) { f.Mode = "Cover" }),
		"zoom below 1":     fitWith(func(f *domain.FrameFit) { f.Zoom = 0.99 }),
		"zoom zero":        fitWith(func(f *domain.FrameFit) { f.Zoom = 0 }),
		"zoom above 4":     fitWith(func(f *domain.FrameFit) { f.Zoom = 4.01 }),
		"zoom NaN":         fitWith(func(f *domain.FrameFit) { f.Zoom = math.NaN() }),
		"focus x negative": fitWith(func(f *domain.FrameFit) { f.FocusXPct = new(-0.01) }),
		"focus y above":    fitWith(func(f *domain.FrameFit) { f.FocusYPct = new(100.01) }),
		"focus x Inf":      fitWith(func(f *domain.FrameFit) { f.FocusXPct = new(math.Inf(1)) }),
	} {
		t.Run(name, func(t *testing.T) {
			fit := fit
			if err := validatePlaybackConfig(domain.PlaybackConfig{Fit: &fit}); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want validation error", err)
			}
		})
	}
}

func TestValidatePlaybackConfigFrameFitFocusFromJSON(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "omitted fit", body: `{}`},
		{name: "zero focus", body: `{"fit":{"mode":"cover","zoom":1,"focus_x_pct":0,"focus_y_pct":0}}`},
		{name: "missing both", body: `{"fit":{"mode":"cover","zoom":1}}`, wantErr: true},
		{name: "missing x", body: `{"fit":{"mode":"cover","zoom":1,"focus_y_pct":50}}`, wantErr: true},
		{name: "missing y", body: `{"fit":{"mode":"cover","zoom":1,"focus_x_pct":50}}`, wantErr: true},
		{name: "null x", body: `{"fit":{"mode":"cover","zoom":1,"focus_x_pct":null,"focus_y_pct":50}}`, wantErr: true},
		{name: "null y", body: `{"fit":{"mode":"cover","zoom":1,"focus_x_pct":50,"focus_y_pct":null}}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var config domain.PlaybackConfig
			if err := json.Unmarshal([]byte(tt.body), &config); err != nil {
				t.Fatalf("decode playback config: %v", err)
			}
			err := validatePlaybackConfig(config)
			if tt.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("error = %v, want validation error", err)
				}
			} else if err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
		})
	}
}

func TestValidatePlaybackConfigRejectsLayoutWithFit(t *testing.T) {
	layout, fit := goodObject(), goodFit()
	if err := validatePlaybackConfig(domain.PlaybackConfig{Layout: &layout, Fit: &fit}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want validation error", err)
	}
}

func cropped(crop domain.StageCrop) domain.StageObject {
	return objectWith(func(o *domain.StageObject) { o.Kind = "image"; o.Crop = &crop })
}

func TestValidatePlaybackConfigAcceptsCrop(t *testing.T) {
	for name, layout := range map[string]domain.StageObject{
		"no crop":        goodObject(),
		"zero crop":      cropped(domain.StageCrop{}),
		"one edge":       cropped(domain.StageCrop{LeftPct: 25}),
		"all edges":      cropped(domain.StageCrop{LeftPct: 10, TopPct: 5, RightPct: 12.5, BottomPct: 30}),
		"axis at limit":  cropped(domain.StageCrop{LeftPct: 45, RightPct: 45, TopPct: 90}),
		"edge at limits": cropped(domain.StageCrop{BottomPct: 90}),
	} {
		t.Run(name, func(t *testing.T) {
			layout := layout
			if err := validatePlaybackConfig(domain.PlaybackConfig{Layout: &layout}); err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
		})
	}
}

func TestValidatePlaybackConfigRejectsBadCrop(t *testing.T) {
	for name, layout := range map[string]domain.StageObject{
		"negative edge":       cropped(domain.StageCrop{LeftPct: -1}),
		"edge above limit":    cropped(domain.StageCrop{TopPct: 90.01}),
		"horizontal too much": cropped(domain.StageCrop{LeftPct: 50, RightPct: 40.01}),
		"vertical too much":   cropped(domain.StageCrop{TopPct: 60, BottomPct: 31}),
		"NaN edge":            cropped(domain.StageCrop{RightPct: math.NaN()}),
	} {
		t.Run(name, func(t *testing.T) {
			layout := layout
			if err := validatePlaybackConfig(domain.PlaybackConfig{Layout: &layout}); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want validation error", err)
			}
		})
	}
}

func TestValidateStudioLayoutMetadataRejectsCropOnStudioObjects(t *testing.T) {
	crop := map[string]any{"left_pct": 10.0, "top_pct": 0.0, "right_pct": 0.0, "bottom_pct": 0.0}
	for _, key := range []string{"avatar", "order_tag"} {
		metadata := studioMeta(map[string]any{key: stageMap(map[string]any{"crop": crop})})
		if err := validateStudioLayoutMetadata(metadata); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("%s: error = %v, want validation error", key, err)
		}
	}
}

func TestUpdateSessionAssetStoresBackgroundFit(t *testing.T) {
	uc, assets := newLayoutAssetUsecase(t)
	attachment, err := uc.AttachAsset(context.Background(), "tenant-1", "sess-1", "user-1", domain.AttachAssetRequest{
		ArtifactID: "art-1", Role: domain.RoleBackground,
	})
	if err != nil {
		t.Fatalf("AttachAsset() error = %v", err)
	}
	fit := &domain.FrameFit{Mode: "cover", Zoom: 1.6, FocusXPct: new(30.0), FocusYPct: new(70.0)}
	if _, err := uc.UpdateSessionAsset(context.Background(), "tenant-1", "sess-1", attachment.ID, "user-1", domain.UpdateSessionAssetRequest{
		PlaybackConfig: &domain.PlaybackConfig{Autoplay: true, Volume: 1, Fit: fit},
	}); err != nil {
		t.Fatalf("UpdateSessionAsset() error = %v", err)
	}
	if stored := assets.attachments[attachment.ID].PlaybackConfig.Fit; !reflect.DeepEqual(stored, fit) {
		t.Fatalf("stored fit = %+v, want %+v", stored, fit)
	}
	bad := fitWith(func(f *domain.FrameFit) { f.Zoom = 9 })
	if _, err := uc.UpdateSessionAsset(context.Background(), "tenant-1", "sess-1", attachment.ID, "user-1", domain.UpdateSessionAssetRequest{
		PlaybackConfig: &domain.PlaybackConfig{Fit: &bad},
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want validation error", err)
	}
	if stored := assets.attachments[attachment.ID].PlaybackConfig.Fit; !reflect.DeepEqual(stored, fit) {
		t.Fatalf("stored fit after rejected update = %+v, want the original %+v", stored, fit)
	}
}
