package usecase

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func (f *overlayFixture) setMetadata(t *testing.T, metadata map[string]any) {
	t.Helper()
	f.session.Metadata = metadata
	if err := f.repo.UpdateSession(context.Background(), f.session); err != nil {
		t.Fatal(err)
	}
}

func (f *overlayFixture) attachWithPlayback(t *testing.T, role domain.SessionAssetRole, playback domain.PlaybackConfig) {
	t.Helper()
	f.attach(t, role)
	attachment := f.assets.attachments["attachment-1"]
	attachment.PlaybackConfig = playback
	if err := f.assets.UpdateAttachment(context.Background(), attachment); err != nil {
		t.Fatal(err)
	}
}

// startEgress starts the egress the way the session's platform does: the P0 media path or the plain RTMP path.
func (f *overlayFixture) startEgress(t *testing.T, p0 bool) {
	t.Helper()
	var err error
	if p0 {
		err = f.startP0(t)
	} else {
		_, err = f.uc.StartEgress(context.Background(), f.session.TenantID, f.session.ID, "owner", domain.LiveKitStartEgressRequest{
			RTMPURLs: []string{"rtmps://platform.example/live/key"},
		})
	}
	if err != nil {
		t.Fatalf("the live must start, got %v", err)
	}
}

func overlayOff(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false }

func nonP0Overlay(mutate func(*LiveKitRuntimeOptions, *fakeOverlayResolver)) func(*LiveKitRuntimeOptions, *fakeOverlayResolver) {
	return func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
		o.P0Sessions, o.MediaBinder, o.AllowDirectOutputSecrets = nil, nil, true
		mutate(o, r)
	}
}

func TestManifestCarriesTheStudioLayoutOfAvatarAndOrderTag(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.setMetadata(t, studioMeta(map[string]any{
		"avatar":    stageMap(map[string]any{"x_pct": 30.0, "y_pct": 70.0, "w_pct": 55.0, "rotation_deg": 12.0, "z": 4.0}),
		"order_tag": stageMap(map[string]any{"x_pct": 80.0, "y_pct": 10.0, "w_pct": 25.0, "z": 9.0}),
	}))
	got := f.manifest(t).Layout
	want := &domain.StudioLayout{
		Avatar:   &domain.StageObject{XPct: 30, YPct: 70, WPct: 55, RotationDeg: 12, Z: 4},
		OrderTag: &domain.StageObject{XPct: 80, YPct: 10, WPct: 25, Z: 9},
	}
	if got == nil || *got.Avatar != *want.Avatar || *got.OrderTag != *want.OrderTag {
		t.Fatalf("layout = %+v, want %+v", got, want)
	}
}

func TestManifestStudioLayoutWithOnlyAnOrderTagLeavesTheAvatarUnplaced(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.setMetadata(t, studioMeta(map[string]any{"order_tag": stageMap(nil)}))
	if got := f.manifest(t).Layout; got == nil || got.Avatar != nil {
		t.Fatalf("layout = %+v, want an order tag and no avatar", got)
	}
}

// The database is not trusted: a hand-edited row cannot push an object outside the validated ranges.
func TestManifestClampsAStudioLayoutThatIsOutOfRangeInTheDatabase(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.setMetadata(t, studioMeta(map[string]any{
		"avatar": stageMap(map[string]any{"x_pct": -900.0, "y_pct": 900.0, "w_pct": 0.0, "rotation_deg": 720.0, "z": 5000.0}),
	}))
	got := f.manifest(t).Layout.Avatar
	want := domain.StageObject{XPct: -20, YPct: 120, WPct: 2, RotationDeg: 180, Z: 99}
	if *got != want {
		t.Fatalf("avatar = %+v, want clamped %+v", *got, want)
	}
}

func TestManifestDropsAnUnreadableStudioLayout(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.setMetadata(t, map[string]any{studioLayoutMetadataKey: "garbage"})
	if got := f.manifest(t).Layout; got != nil {
		t.Fatalf("layout = %+v, want none", got)
	}
}

func TestManifestWithoutStudioLayoutOmitsTheLayoutKey(t *testing.T) {
	f := newOverlayFixture(t, nil)
	encoded, err := json.Marshal(f.manifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"layout"`) {
		t.Fatalf("manifest json = %s, want no layout key", encoded)
	}
}

func TestManifestAssetLayoutTravelsInsidePlayback(t *testing.T) {
	f := newOverlayFixture(t, nil)
	layout := domain.StageObject{Kind: "sticker", XPct: 20, YPct: 25, WPct: 18, RotationDeg: -15, Z: 7}
	f.attachWithPlayback(t, domain.RoleOverlay, domain.PlaybackConfig{Autoplay: true, Volume: 1, Layout: &layout})
	got := f.manifest(t).Assets[0].Playback.Layout
	if got == nil || *got != layout {
		t.Fatalf("asset playback layout = %+v, want %+v", got, layout)
	}
}

func TestManifestAssetLayoutIsSerialisedUnderPlaybackLayout(t *testing.T) {
	f := newOverlayFixture(t, nil)
	layout := domain.StageObject{Kind: "image", XPct: 50, YPct: 50, WPct: 60, Z: 2}
	f.attachWithPlayback(t, domain.RoleOverlay, domain.PlaybackConfig{Layout: &layout})
	encoded, err := json.Marshal(f.manifest(t).Assets[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"layout":{"kind":"image","x_pct":50,"y_pct":50,"w_pct":60,"rotation_deg":0,"z":2}`) {
		t.Fatalf("asset json = %s", encoded)
	}
}

func TestManifestAssetWithoutLayoutKeepsPlaybackUnchanged(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.attachWithPlayback(t, domain.RoleOverlay, domain.PlaybackConfig{Autoplay: true, Volume: 1})
	if got := f.manifest(t).Assets[0].Playback.Layout; got != nil {
		t.Fatalf("asset playback layout = %+v, want none", got)
	}
}

func TestManifestWithOverlayAndStudioLayoutIsNotMinimal(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.setMetadata(t, studioMeta(map[string]any{"avatar": stageMap(nil)}))
	if manifest := f.manifest(t); manifest.Minimal || manifest.OverlayToken == "" {
		t.Fatalf("minimal = %v, overlay token set = %v; want the full page with a token", manifest.Minimal, manifest.OverlayToken != "")
	}
}

func TestManifestWithOverlayAndNoStudioLayoutStaysMinimal(t *testing.T) {
	f := newOverlayFixture(t, nil)
	if manifest := f.manifest(t); !manifest.Minimal {
		t.Fatal("a plain overlay session must keep the minimal layout")
	}
}

func TestStudioLayoutOnlySessionReachesTheLayoutPage(t *testing.T) {
	layout := studioMeta(map[string]any{"avatar": stageMap(nil)})
	for name, tc := range map[string]struct {
		p0   bool
		opts func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
	}{
		"P0":     {p0: true, opts: overlayOff},
		"non-P0": {opts: nonP0Overlay(overlayOff)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, tc.opts)
			f.setMetadata(t, layout)
			f.startEgress(t, tc.p0)
			if f.client.egressReq.CustomBaseURL == "" {
				t.Fatal("a session that only has a studio_layout must use the layout page")
			}
		})
	}
}

func TestOrderTagOnlyStudioLayoutReachesTheLayoutPage(t *testing.T) {
	f := newOverlayFixture(t, overlayOff)
	f.setMetadata(t, studioMeta(map[string]any{"order_tag": stageMap(nil)}))
	f.startEgress(t, true)
	if f.client.egressReq.CustomBaseURL == "" {
		t.Fatal("an order-tag-only studio_layout must use the layout page")
	}
}

func TestSessionWithoutStudioLayoutKeepsTheGridWhenNothingElseNeedsThePage(t *testing.T) {
	for name, tc := range map[string]struct {
		p0   bool
		opts func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
	}{
		"P0":     {p0: true, opts: overlayOff},
		"non-P0": {opts: nonP0Overlay(overlayOff)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, tc.opts)
			f.startEgress(t, tc.p0)
			if got := f.client.egressReq.CustomBaseURL; got != "" {
				t.Fatalf("custom url %q for a session with no layout, asset, key or overlay", got)
			}
		})
	}
}

func TestSessionWithAnEmptyStudioLayoutKeepsTheGrid(t *testing.T) {
	f := newOverlayFixture(t, overlayOff)
	f.setMetadata(t, studioMeta(map[string]any{}))
	f.startEgress(t, true)
	if got := f.client.egressReq.CustomBaseURL; got != "" {
		t.Fatalf("custom url %q for an empty studio_layout", got)
	}
}

// A studio_layout alone is cosmetic: an unusable page falls back to the plain video instead of failing the live.
func TestStudioLayoutOnlySessionStartsOnTheGridWhenTheLayoutIsUnconfigured(t *testing.T) {
	f := newOverlayFixture(t, nonP0Overlay(func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
		overlayOff(o, r)
		o.StudioLayoutBaseURL = ""
	}))
	f.setMetadata(t, studioMeta(map[string]any{"avatar": stageMap(nil)}))
	f.startEgress(t, false)
	if got := f.client.egressReq.CustomBaseURL; got != "" {
		t.Fatalf("custom url %q although the layout page is unconfigured", got)
	}
}

func TestStudioLayoutDoesNotLetAnAssetSessionFailOpen(t *testing.T) {
	f := newOverlayFixture(t, nonP0Overlay(func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
		overlayOff(o, r)
		o.StudioLayoutBaseURL = ""
	}))
	f.setMetadata(t, studioMeta(map[string]any{"avatar": stageMap(nil)}))
	f.attach(t, domain.RoleBackground)
	if _, err := f.impl.managedStudioLayoutURL(context.Background(), f.session); err == nil {
		t.Fatal("an asset session must keep failing loudly when the layout page is unusable")
	}
}

func TestStudioLayoutOnlySessionGetsTheManagedLayoutUrl(t *testing.T) {
	f := newOverlayFixture(t, nonP0Overlay(overlayOff))
	f.setMetadata(t, studioMeta(map[string]any{"avatar": stageMap(nil)}))
	got, err := f.impl.managedStudioLayoutURL(context.Background(), f.session)
	if err != nil || got == "" {
		t.Fatalf("managed layout url = %q, err = %v, want a url", got, err)
	}
}

func TestSessionWithoutStudioLayoutGetsNoManagedLayoutUrl(t *testing.T) {
	f := newOverlayFixture(t, nonP0Overlay(overlayOff))
	got, err := f.impl.managedStudioLayoutURL(context.Background(), f.session)
	if err != nil || got != "" {
		t.Fatalf("managed layout url = %q, err = %v, want none", got, err)
	}
}
