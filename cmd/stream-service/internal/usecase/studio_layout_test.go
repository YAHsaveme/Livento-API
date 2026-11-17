package usecase

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func goodObject() domain.StageObject {
	return domain.StageObject{XPct: 50, YPct: 50, WPct: 40, RotationDeg: 0, Z: 1}
}

func objectWith(mutate func(*domain.StageObject)) domain.StageObject {
	o := goodObject()
	mutate(&o)
	return o
}

func TestValidatePlaybackConfigRejectsBadAssetLayout(t *testing.T) {
	for name, layout := range map[string]domain.StageObject{
		"NaN x":                objectWith(func(o *domain.StageObject) { o.XPct = math.NaN() }),
		"+Inf y":               objectWith(func(o *domain.StageObject) { o.YPct = math.Inf(1) }),
		"-Inf width":           objectWith(func(o *domain.StageObject) { o.WPct = math.Inf(-1) }),
		"NaN rotation":         objectWith(func(o *domain.StageObject) { o.RotationDeg = math.NaN() }),
		"x just below range":   objectWith(func(o *domain.StageObject) { o.XPct = -20.01 }),
		"x just above range":   objectWith(func(o *domain.StageObject) { o.XPct = 120.01 }),
		"y just above range":   objectWith(func(o *domain.StageObject) { o.YPct = 120.01 }),
		"width just below":     objectWith(func(o *domain.StageObject) { o.WPct = 1.99 }),
		"width just above":     objectWith(func(o *domain.StageObject) { o.WPct = 200.01 }),
		"rotation above":       objectWith(func(o *domain.StageObject) { o.RotationDeg = 180.01 }),
		"rotation below":       objectWith(func(o *domain.StageObject) { o.RotationDeg = -180.01 }),
		"z above":              objectWith(func(o *domain.StageObject) { o.Z = 100 }),
		"z negative":           objectWith(func(o *domain.StageObject) { o.Z = -1 }),
		"unknown kind":         objectWith(func(o *domain.StageObject) { o.Kind = "banner" }),
		"kind is case-checked": objectWith(func(o *domain.StageObject) { o.Kind = "Sticker" }),
	} {
		t.Run(name, func(t *testing.T) {
			layout := layout
			err := validatePlaybackConfig(domain.PlaybackConfig{Layout: &layout})
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want validation error", err)
			}
		})
	}
}

func TestValidatePlaybackConfigAcceptsAssetLayout(t *testing.T) {
	for name, layout := range map[string]domain.StageObject{
		"typical":          goodObject(),
		"all lower bounds": {Kind: "overlay", XPct: -20, YPct: -20, WPct: 2, RotationDeg: -180, Z: 0},
		"all upper bounds": {Kind: "image", XPct: 120, YPct: 120, WPct: 200, RotationDeg: 180, Z: 99},
		"sticker":          objectWith(func(o *domain.StageObject) { o.Kind = "sticker" }),
	} {
		t.Run(name, func(t *testing.T) {
			layout := layout
			if err := validatePlaybackConfig(domain.PlaybackConfig{Layout: &layout}); err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
		})
	}
}

func TestValidatePlaybackConfigAcceptsNoLayout(t *testing.T) {
	if err := validatePlaybackConfig(domain.PlaybackConfig{Autoplay: true, Volume: 1}); err != nil {
		t.Fatalf("error = %v, want nil", err)
	}
}

func newLayoutAssetUsecase(t *testing.T) (domain.SessionAssetUsecase, *memoryAssetRepo) {
	t.Helper()
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	assets := newMemoryAssetRepo()
	sessions.sessions["sess-1"] = &domain.StreamSession{ID: "sess-1", TenantID: "tenant-1", Status: domain.StatusScheduled}
	assets.artifacts["art-1"] = &domain.GenerationArtifact{
		ID: "art-1", TenantID: "tenant-1", Type: domain.ArtifactTypeImage, StorageKey: "key",
		URL: "https://example.com/sticker.png", Status: domain.ArtifactStatusReady, CreatedAt: now,
	}
	return NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now}), assets
}

func attachSticker(t *testing.T, uc domain.SessionAssetUsecase, layout *domain.StageObject) *domain.SessionAssetAttachment {
	t.Helper()
	attachment, err := uc.AttachAsset(context.Background(), "tenant-1", "sess-1", "user-1", domain.AttachAssetRequest{
		ArtifactID: "art-1", Role: domain.RoleOverlay,
		PlaybackConfig: &domain.PlaybackConfig{Autoplay: true, Volume: 1, Layout: layout},
	})
	if err != nil {
		t.Fatalf("AttachAsset() error = %v", err)
	}
	return attachment
}

func TestAttachAssetStoresLayout(t *testing.T) {
	uc, assets := newLayoutAssetUsecase(t)
	layout := objectWith(func(o *domain.StageObject) { o.Kind = "sticker" })
	attachment := attachSticker(t, uc, &layout)
	stored := assets.attachments[attachment.ID].PlaybackConfig.Layout
	if stored == nil || *stored != layout {
		t.Fatalf("stored layout = %+v, want %+v", stored, layout)
	}
}

func TestAttachAssetRejectsInvalidLayout(t *testing.T) {
	uc, _ := newLayoutAssetUsecase(t)
	layout := objectWith(func(o *domain.StageObject) { o.WPct = 500 })
	_, err := uc.AttachAsset(context.Background(), "tenant-1", "sess-1", "user-1", domain.AttachAssetRequest{
		ArtifactID: "art-1", Role: domain.RoleOverlay, PlaybackConfig: &domain.PlaybackConfig{Layout: &layout},
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want validation error", err)
	}
}

func TestUpdateSessionAssetKeepsLayoutWhenClientResendsIt(t *testing.T) {
	uc, assets := newLayoutAssetUsecase(t)
	layout := goodObject()
	attachment := attachSticker(t, uc, &layout)
	moved := objectWith(func(o *domain.StageObject) { o.XPct = 80 })
	_, err := uc.UpdateSessionAsset(context.Background(), "tenant-1", "sess-1", attachment.ID, "user-1", domain.UpdateSessionAssetRequest{
		PlaybackConfig: &domain.PlaybackConfig{Autoplay: true, Volume: 0.5, Layout: &moved},
	})
	if err != nil {
		t.Fatalf("UpdateSessionAsset() error = %v", err)
	}
	stored := assets.attachments[attachment.ID].PlaybackConfig.Layout
	if stored == nil || *stored != moved {
		t.Fatalf("stored layout = %+v, want %+v", stored, moved)
	}
}

func TestUpdateSessionAssetRejectsInvalidLayoutAndKeepsTheOldOne(t *testing.T) {
	uc, assets := newLayoutAssetUsecase(t)
	layout := goodObject()
	attachment := attachSticker(t, uc, &layout)
	bad := objectWith(func(o *domain.StageObject) { o.RotationDeg = 400 })
	_, err := uc.UpdateSessionAsset(context.Background(), "tenant-1", "sess-1", attachment.ID, "user-1", domain.UpdateSessionAssetRequest{
		PlaybackConfig: &domain.PlaybackConfig{Layout: &bad},
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want validation error", err)
	}
	if stored := assets.attachments[attachment.ID].PlaybackConfig.Layout; stored == nil || *stored != layout {
		t.Fatalf("stored layout = %+v, want the original %+v", stored, layout)
	}
}

func TestUpdateSessionAssetRoleOnlyKeepsStoredLayout(t *testing.T) {
	uc, assets := newLayoutAssetUsecase(t)
	layout := goodObject()
	attachment := attachSticker(t, uc, &layout)
	order := 3
	if _, err := uc.UpdateSessionAsset(context.Background(), "tenant-1", "sess-1", attachment.ID, "user-1", domain.UpdateSessionAssetRequest{SortOrder: &order}); err != nil {
		t.Fatalf("UpdateSessionAsset() error = %v", err)
	}
	if stored := assets.attachments[attachment.ID].PlaybackConfig.Layout; stored == nil || *stored != layout {
		t.Fatalf("stored layout = %+v, want %+v", stored, layout)
	}
}

func studioMeta(layout map[string]any) map[string]any {
	return map[string]any{studioLayoutMetadataKey: layout}
}

func stageMap(overrides map[string]any) map[string]any {
	m := map[string]any{"x_pct": 50.0, "y_pct": 50.0, "w_pct": 40.0, "rotation_deg": 0.0, "z": 1.0}
	for k, v := range overrides {
		m[k] = v
	}
	return m
}

func TestValidateStudioLayoutMetadataAcceptsValidShapes(t *testing.T) {
	for name, metadata := range map[string]map[string]any{
		"no studio_layout":    {"studio_canvas_format": "portrait"},
		"nil metadata":        nil,
		"empty layout":        studioMeta(map[string]any{}),
		"avatar only":         studioMeta(map[string]any{"avatar": stageMap(nil)}),
		"order tag only":      studioMeta(map[string]any{"order_tag": stageMap(nil)}),
		"both":                studioMeta(map[string]any{"avatar": stageMap(nil), "order_tag": stageMap(map[string]any{"z": 9.0})}),
		"boundary values":     studioMeta(map[string]any{"avatar": stageMap(map[string]any{"x_pct": -20.0, "w_pct": 200.0, "rotation_deg": 180.0, "z": 99.0})}),
		"explicit null entry": studioMeta(map[string]any{"avatar": nil}),
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateStudioLayoutMetadata(metadata); err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
		})
	}
}

func TestValidateStudioLayoutMetadataRejectsInvalidShapes(t *testing.T) {
	for name, metadata := range map[string]map[string]any{
		"NaN coordinate":      studioMeta(map[string]any{"avatar": stageMap(map[string]any{"x_pct": math.NaN()})}),
		"+Inf coordinate":     studioMeta(map[string]any{"avatar": stageMap(map[string]any{"y_pct": math.Inf(1)})}),
		"x out of range":      studioMeta(map[string]any{"avatar": stageMap(map[string]any{"x_pct": 121.0})}),
		"width zero":          studioMeta(map[string]any{"order_tag": stageMap(map[string]any{"w_pct": 0.0})}),
		"width missing":       studioMeta(map[string]any{"order_tag": map[string]any{"x_pct": 50.0, "y_pct": 50.0}}),
		"rotation out":        studioMeta(map[string]any{"avatar": stageMap(map[string]any{"rotation_deg": -181.0})}),
		"z out of range":      studioMeta(map[string]any{"avatar": stageMap(map[string]any{"z": 100.0})}),
		"z fractional":        studioMeta(map[string]any{"avatar": stageMap(map[string]any{"z": 1.5})}),
		"unknown object key":  studioMeta(map[string]any{"logo": stageMap(nil)}),
		"unknown field":       studioMeta(map[string]any{"avatar": stageMap(map[string]any{"scale": 2.0})}),
		"kind on avatar":      studioMeta(map[string]any{"avatar": stageMap(map[string]any{"kind": "sticker"})}),
		"studio_layout text":  {studioLayoutMetadataKey: "full-screen"},
		"object not an obj":   studioMeta(map[string]any{"avatar": "centre"}),
		"field wrong type":    studioMeta(map[string]any{"avatar": stageMap(map[string]any{"x_pct": "50"})}),
		"studio_layout array": {studioLayoutMetadataKey: []any{stageMap(nil)}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateStudioLayoutMetadata(metadata); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want validation error", err)
			}
		})
	}
}

func newScheduledTikTokSession(t *testing.T) (domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	uc := NewStreamUsecase(newMemoryRepo(), &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	endAt := now.Add(2 * time.Hour)
	session, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", domain.CreateSessionRequest{
		AIHostID: "host-1", AIHostConfigID: "config-1", Title: "Studio layout live",
		Platform: domain.PlatformTikTok, PlatformAccountID: "tiktok-account-1",
		ScheduledStartAt: now.Add(time.Hour), ScheduledEndAt: &endAt,
	})
	if err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	return uc, session
}

func TestUpdateSessionStoresValidStudioLayout(t *testing.T) {
	uc, session := newScheduledTikTokSession(t)
	updated, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{
		Metadata: studioMeta(map[string]any{"avatar": stageMap(nil)}),
	})
	if err != nil {
		t.Fatalf("UpdateSession error = %v", err)
	}
	if _, ok := updated.Metadata[studioLayoutMetadataKey]; !ok {
		t.Fatalf("metadata = %#v, want studio_layout kept", updated.Metadata)
	}
}

func TestUpdateSessionRejectsInvalidStudioLayout(t *testing.T) {
	uc, session := newScheduledTikTokSession(t)
	_, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{
		Metadata: studioMeta(map[string]any{"avatar": stageMap(map[string]any{"w_pct": 900.0})}),
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want validation error", err)
	}
}

func TestUpdateSessionWithoutStudioLayoutStillWorks(t *testing.T) {
	uc, session := newScheduledTikTokSession(t)
	title := "Renamed"
	if _, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{Title: &title}); err != nil {
		t.Fatalf("UpdateSession error = %v", err)
	}
}
