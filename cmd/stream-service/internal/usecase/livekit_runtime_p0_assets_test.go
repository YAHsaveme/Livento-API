package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// failingListAssets reads like the repository except that listing the session's assets is down.
type failingListAssets struct{ domain.SessionAssetRepository }

func (failingListAssets) ListSessionAssets(context.Context, string, string) ([]*domain.SessionAssetAttachment, error) {
	return nil, errors.New("db down")
}

// A P0 session reaches the layout page for its own background/overlay assets even with no order card and no keyed
// avatar; everything that cannot prepare the page, or has nothing to draw, keeps the default grid and still starts.
func TestEgressUsesTheLayoutPageForSessionsWithCompositionAssets(t *testing.T) {
	overlayOff := func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false }
	nonP0 := func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
		overlayOff(o, r)
		o.P0Sessions, o.MediaBinder, o.AllowDirectOutputSecrets = nil, nil, true
	}
	for name, tc := range map[string]struct {
		mutate     func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
		role       domain.SessionAssetRole
		attach     bool
		listFails  bool
		nonP0      bool
		wantLayout bool
	}{
		"p0, background asset":                     {mutate: overlayOff, role: domain.RoleBackground, attach: true, wantLayout: true},
		"p0, overlay asset":                        {mutate: overlayOff, role: domain.RoleOverlay, attach: true, wantLayout: true},
		"p0, background asset and order card":      {role: domain.RoleBackground, attach: true, wantLayout: true},
		"p0, no asset stays grid":                  {mutate: overlayOff},
		"p0, asset role outside the composition":   {mutate: overlayOff, role: domain.RoleThumbnail, attach: true},
		"p0, asset list fails stays grid":          {mutate: overlayOff, role: domain.RoleBackground, attach: true, listFails: true},
		"p0, asset but layout unconfigured":        {mutate: func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) { overlayOff(o, r); o.StudioLayoutBaseURL = "" }, role: domain.RoleBackground, attach: true},
		"non-p0, background asset":                 {mutate: nonP0, role: domain.RoleBackground, attach: true, nonP0: true, wantLayout: true},
		"non-p0, no asset stays grid":              {mutate: nonP0, nonP0: true},
		"non-p0, asset list fails keeps the error": {mutate: nonP0, role: domain.RoleBackground, attach: true, listFails: true, nonP0: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, tc.mutate)
			if tc.attach {
				f.attach(t, tc.role)
			}
			if tc.listFails {
				f.impl.assets = failingListAssets{f.assets}
			}
			var err error
			if tc.nonP0 {
				_, err = f.uc.StartEgress(context.Background(), f.session.TenantID, f.session.ID, "owner", domain.LiveKitStartEgressRequest{
					RTMPURLs: []string{"rtmps://platform.example/live/key"},
				})
			} else {
				err = f.startP0(t)
			}
			if tc.nonP0 && tc.listFails {
				// The managed layout is mandatory off P0: an unreadable asset list is today's loud failure.
				if err == nil || f.client.startCalls != 0 {
					t.Fatalf("err = %v, starts = %d, want a failure before any egress starts", err, f.client.startCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("the live must start, got %v", err)
			}
			if got := f.client.egressReq.CustomBaseURL != ""; got != tc.wantLayout || f.client.startCalls != 1 {
				t.Fatalf("layout page used = %v (starts %d), want %v", got, f.client.startCalls, tc.wantLayout)
			}
		})
	}
}

// The manifest of such a session lists the assets, carries the order-card token when the card applies and is not the
// minimal layout, so the page keeps drawing the assets under and over the avatar.
func TestP0AssetSessionManifestKeepsTheFullLayoutWithTheOrderCard(t *testing.T) {
	for name, tc := range map[string]struct {
		role      domain.SessionAssetRole
		cardOff   bool
		wantToken bool
	}{
		"background and order card": {role: domain.RoleBackground, wantToken: true},
		"overlay and order card":    {role: domain.RoleOverlay, wantToken: true},
		"background, card off":      {role: domain.RoleBackground, cardOff: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, nil)
			f.attach(t, tc.role)
			f.resolver.state.Enabled = !tc.cardOff
			if err := f.startP0(t); err != nil {
				t.Fatal(err)
			}
			manifest := f.manifest(t)
			if len(manifest.Assets) != 1 || manifest.Assets[0].Role != tc.role || manifest.Minimal || (manifest.OverlayToken != "") != tc.wantToken {
				t.Fatalf("assets = %+v, minimal = %v, overlay_token set = %v; want one %s asset, full layout, token %v",
					manifest.Assets, manifest.Minimal, manifest.OverlayToken != "", tc.role, tc.wantToken)
			}
		})
	}
}
