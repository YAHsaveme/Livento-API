package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

var liveEditStatuses = []struct {
	status  domain.StreamStatus
	allowed bool
}{
	{domain.StatusDraft, true},
	{domain.StatusScheduled, true},
	{domain.StatusPreparing, true},
	{domain.StatusReady, true},
	{domain.StatusLive, true},
	{domain.StatusPaused, true},
	{domain.StatusEnding, false},
	{domain.StatusEnded, false},
	{domain.StatusCanceled, false},
	{domain.StatusFailed, false},
}

func avatarOnlyLayout() map[string]any {
	return studioMeta(map[string]any{"avatar": stageMap(map[string]any{"x_pct": 33.0})})
}

func TestUpdateSessionStudioLayoutStatusMatrix(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	for _, tc := range liveEditStatuses {
		t.Run(string(tc.status), func(t *testing.T) {
			repo := newMemoryRepo()
			session := createRuntimeTestSession(t, repo, now, tc.status)
			repo.sessions[session.ID].Cast = []domain.StreamCastMember{{AIHostID: "host-1", AIHostConfigID: "config-1", Role: domain.StreamCastRolePrimary}} // draft/scheduled edits revalidate the whole session
			uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

			updated, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{Metadata: avatarOnlyLayout()})
			if !tc.allowed {
				if !errors.Is(err, domain.ErrInvalidStatusTransition) {
					t.Fatalf("error = %v, want ErrInvalidStatusTransition", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("UpdateSession returned error: %v", err)
			}
			if layout := studioLayoutFromMetadata(updated.Metadata); layout == nil || layout.Avatar == nil || layout.Avatar.XPct != 33 {
				t.Fatalf("stored layout = %+v", layout)
			}
		})
	}
}

// A live edit merges: runtime-owned metadata keys survive, and nothing but studio_layout can be edited.
func TestLiveStudioLayoutEditKeepsRuntimeMetadataAndRejectsOtherFields(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusLive)
	repo.sessions[session.ID].Metadata = map[string]any{"runtime_generation": 7.0, "studio_canvas_format": "landscape"}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

	req := domain.UpdateSessionRequest{Metadata: map[string]any{
		studioLayoutMetadataKey: stageMapObject("avatar", map[string]any{"y_pct": 80.0}),
		"runtime_generation":    99.0, // ignored: only studio_layout is applied past scheduled
	}}
	updated, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Metadata["runtime_generation"] != 7.0 || updated.Metadata["studio_canvas_format"] != "landscape" {
		t.Fatalf("runtime metadata not preserved: %#v", updated.Metadata)
	}
	if layout := studioLayoutFromMetadata(updated.Metadata); layout == nil || layout.Avatar.YPct != 80 {
		t.Fatalf("layout = %+v", layout)
	}

	title := "renamed"
	if _, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{Title: &title}); !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("title edit while live: %v, want ErrInvalidStatusTransition", err)
	}
	if _, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{Metadata: studioMeta(map[string]any{"avatar": stageMap(map[string]any{"w_pct": 500.0})})}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("out-of-range live layout: %v, want ErrValidation", err)
	}

	cleared, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{Metadata: map[string]any{studioLayoutMetadataKey: nil}})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := cleared.Metadata[studioLayoutMetadataKey]; has || cleared.Metadata["runtime_generation"] != 7.0 {
		t.Fatalf("null must clear only studio_layout: %#v", cleared.Metadata)
	}
}

func stageMapObject(name string, overrides map[string]any) map[string]any {
	return map[string]any{name: stageMap(overrides)}
}

// Asset attach / playback_config patch / detach follow the same status matrix, for every live-editable role.
func TestSessionAssetLiveEditStatusMatrix(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	layout := &domain.StageObject{Kind: "sticker", XPct: -20, YPct: 120, WPct: 200, RotationDeg: 180, Z: 99}
	for _, tc := range liveEditStatuses {
		for _, role := range []domain.SessionAssetRole{domain.RoleBackground, domain.RoleOverlay, domain.RoleAudioTrack} {
			t.Run(string(tc.status)+"/"+string(role), func(t *testing.T) {
				sessions, assets := newMemoryRepo(), newMemoryAssetRepo()
				session := createRuntimeTestSession(t, sessions, now, tc.status)
				assets.artifacts["art-1"] = &domain.GenerationArtifact{ID: "art-1", TenantID: session.TenantID, Type: domain.ArtifactTypeImage, StorageKey: "k", Status: domain.ArtifactStatusReady}
				uc := NewSessionAssetUsecase(sessions, assets, nil, nil, fixedClock{now: now})
				ctx := context.Background()

				attached, err := uc.AttachAsset(ctx, session.TenantID, session.ID, "u", domain.AttachAssetRequest{ArtifactID: "art-1", Role: role})
				if !tc.allowed {
					if !errors.Is(err, domain.ErrSessionNotEditable) {
						t.Fatalf("attach error = %v, want ErrSessionNotEditable", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("attach: %v", err)
				}
				playback := domain.PlaybackConfig{Autoplay: true, Volume: 0.5, DuckingLevel: 0.3, FadeMS: 500}
				if role == domain.RoleOverlay {
					playback.Layout = layout
				}
				updated, err := uc.UpdateSessionAsset(ctx, session.TenantID, session.ID, attached.ID, "u", domain.UpdateSessionAssetRequest{PlaybackConfig: &playback})
				if err != nil {
					t.Fatalf("playback patch: %v", err)
				}
				if updated.PlaybackConfig.Volume != 0.5 || (role == domain.RoleOverlay && updated.PlaybackConfig.Layout.Z != 99) {
					t.Fatalf("playback not stored: %+v", updated.PlaybackConfig)
				}
				if err := uc.DetachSessionAsset(ctx, session.TenantID, session.ID, attached.ID, "u"); err != nil {
					t.Fatalf("detach: %v", err)
				}
			})
		}
	}
}

// The egress layout page polls the manifest: every live edit shows up on the next poll and none of them starts a new egress.
func TestLiveEditsReachTheManifestWithoutRestartingTheEgress(t *testing.T) {
	f := newOverlayFixture(t, nonP0Overlay(func(*LiveKitRuntimeOptions, *fakeOverlayResolver) {}))
	f.repo.sessions[f.session.ID].Status = domain.StatusLive
	f.startEgress(t, false)
	f.client.listItems = []*lkproto.EgressInfo{compatibleStreamEgress("EG_test")} // the running egress, compatible by output mode
	if f.client.startCalls != 1 || f.client.egressReq.CustomBaseURL == "" {
		t.Fatalf("setup: startCalls=%d url=%q", f.client.startCalls, f.client.egressReq.CustomBaseURL)
	}

	ctx := context.Background()
	streams := NewStreamUsecase(f.repo, &recordingPublisher{}, nil, Options{Clock: f.clock})
	assetUC := NewSessionAssetUsecase(f.repo, f.assets, nil, nil, f.clock)
	tenant, id := f.session.TenantID, f.session.ID

	if m := f.manifest(t); m.Layout != nil || len(m.Assets) != 0 {
		t.Fatalf("before edits: layout=%+v assets=%d", m.Layout, len(m.Assets))
	}

	if _, err := streams.UpdateSession(ctx, tenant, id, "owner", domain.UpdateSessionRequest{Metadata: avatarOnlyLayout()}); err != nil {
		t.Fatal(err)
	}
	if m := f.manifest(t); m.Layout == nil || m.Layout.Avatar.XPct != 33 {
		t.Fatalf("manifest layout after live edit = %+v", m.Layout)
	}

	f.assets.artifacts["bg"] = &domain.GenerationArtifact{ID: "bg", TenantID: tenant, Type: domain.ArtifactTypeImage, StorageKey: "studio/tenant-1/bg/source.webp", Status: domain.ArtifactStatusReady}
	att, err := assetUC.AttachAsset(ctx, tenant, id, "owner", domain.AttachAssetRequest{ArtifactID: "bg", Role: domain.RoleOverlay,
		PlaybackConfig: &domain.PlaybackConfig{Autoplay: true, Volume: 1, Layout: &domain.StageObject{Kind: "sticker", XPct: 10, YPct: 10, WPct: 20}}})
	if err != nil {
		t.Fatal(err)
	}
	if m := f.manifest(t); len(m.Assets) != 1 || m.Assets[0].Playback.Layout.XPct != 10 {
		t.Fatalf("manifest assets after attach = %+v", m.Assets)
	}

	moved := domain.PlaybackConfig{Autoplay: true, Volume: 1, Layout: &domain.StageObject{Kind: "sticker", XPct: 77, YPct: 10, WPct: 20}}
	if _, err := assetUC.UpdateSessionAsset(ctx, tenant, id, att.ID, "owner", domain.UpdateSessionAssetRequest{PlaybackConfig: &moved}); err != nil {
		t.Fatal(err)
	}
	if m := f.manifest(t); m.Assets[0].Playback.Layout.XPct != 77 {
		t.Fatalf("manifest after playback patch = %+v", m.Assets[0].Playback.Layout)
	}

	if err := assetUC.DetachSessionAsset(ctx, tenant, id, att.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if m := f.manifest(t); len(m.Assets) != 0 {
		t.Fatalf("manifest after detach = %+v", m.Assets)
	}

	// Asking for the egress again reuses the running one: layout and assets are not part of its compatibility.
	f.startEgress(t, false)
	if f.client.startCalls != 1 {
		t.Fatalf("StartRoomCompositeEgress called %d times, want 1 (live edits must not restart the egress)", f.client.startCalls)
	}
}

// A P0 live with the studio feature on always starts on the layout page, even with nothing to draw yet, so later live
// edits can show on air. Every other row keeps today's behaviour. The overlay card is switched off for each row so only
// the studio flag, the platform path and the assets decide.
func TestEgressLayoutPageMatrixForP0StudioFlagAndAssets(t *testing.T) {
	for name, tc := range map[string]struct {
		p0, flag, asset, wantPage bool
	}{
		"P0, flag on, no asset":      {p0: true, flag: true, wantPage: true},
		"P0, flag on, asset":         {p0: true, flag: true, asset: true, wantPage: true},
		"P0, flag off, no asset":     {p0: true},
		"P0, flag off, asset":        {p0: true, asset: true, wantPage: true},
		"non-P0, flag on, no asset":  {flag: true},
		"non-P0, flag on, asset":     {flag: true, asset: true, wantPage: true},
		"non-P0, flag off, no asset": {},
		"non-P0, flag off, asset":    {asset: true, wantPage: true},
	} {
		t.Run(name, func(t *testing.T) {
			setup := func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
				o.StudioOverlayEnabled = tc.flag
				r.state.Enabled = false
			}
			if !tc.p0 {
				setup = nonP0Overlay(setup)
			}
			f := newOverlayFixture(t, setup)
			if tc.asset {
				f.attach(t, domain.RoleBackground)
			}
			f.startEgress(t, tc.p0)
			if got := f.client.egressReq.CustomBaseURL != ""; got != tc.wantPage {
				t.Fatalf("layout page used = %v, want %v", got, tc.wantPage)
			}
		})
	}
}

// The empty page a P0 live now starts on must look like the default grid, and polling it must be valid.
func TestEmptyP0ManifestIsMinimalAndValid(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate      func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
		wantMinimal bool
	}{
		"P0, flag on, overlay card off": {mutate: func(_ *LiveKitRuntimeOptions, r *fakeOverlayResolver) { r.state.Enabled = false }, wantMinimal: true},
		"P0, flag on, overlay card on":  {mutate: func(*LiveKitRuntimeOptions, *fakeOverlayResolver) {}, wantMinimal: true},
		"P0, flag off":                  {mutate: overlayOff},
		"non-P0, flag on, card off": {mutate: nonP0Overlay(func(_ *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
			r.state.Enabled = false
		})},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, tc.mutate)
			m := f.manifest(t)
			if m.Minimal != tc.wantMinimal || m.Assets == nil || m.Cast == nil || m.Layout != nil || m.Chroma != nil {
				t.Fatalf("manifest = %+v, want minimal=%v with empty non-nil assets/cast", m, tc.wantMinimal)
			}
		})
	}
}

func TestEmptyP0LayoutPageDoesNotRestartARunningEgress(t *testing.T) {
	f := newOverlayFixture(t, func(_ *LiveKitRuntimeOptions, r *fakeOverlayResolver) { r.state.Enabled = false })
	f.repo.sessions[f.session.ID].Status = domain.StatusLive
	f.startEgress(t, true)
	if f.client.startCalls != 1 || f.client.egressReq.CustomBaseURL == "" {
		t.Fatalf("setup: startCalls=%d url=%q", f.client.startCalls, f.client.egressReq.CustomBaseURL)
	}
	f.client.listItems = []*lkproto.EgressInfo{compatibleStreamEgress("EG_test")}
	f.attach(t, domain.RoleBackground) // a live edit after the start
	f.startEgress(t, true)
	if f.client.startCalls != 1 {
		t.Fatalf("StartRoomCompositeEgress called %d times, want 1", f.client.startCalls)
	}
}
