package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// fakeAvatarChroma answers like the repository: a key only for the exact (tenant, avatar) pair.
type fakeAvatarChroma struct {
	keys map[string]string
	err  error
}

func (f *fakeAvatarChroma) ChromaKey(_ context.Context, tenantID, avatarID string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.keys[tenantID+"/"+avatarID], nil
}

const greenKey = "#00FF00"

func withChroma(mutate func(*LiveKitRuntimeOptions, *fakeOverlayResolver)) func(*LiveKitRuntimeOptions, *fakeOverlayResolver) {
	return func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
		o.AvatarChroma = &fakeAvatarChroma{keys: map[string]string{"tenant-1/avatar-green": greenKey}}
		o.MediaSourceResolver = &fakeAIRuntimeMediaSourceResolver{sources: []domain.StudioLayoutMediaSource{
			{AIHostID: "host-1", Role: domain.StreamCastRolePrimary, Position: 0, Primary: true, LiveKitURL: "wss://livekit.test", Token: "t1"},
			{AIHostID: "host-2", Role: domain.StreamCastRoleCohost, Position: 1, LiveKitURL: "wss://livekit.test", Token: "t2"},
		}}
		if mutate != nil {
			mutate(o, r)
		}
	}
}

// setCast stores one cast member per avatar id ("" = no catalog avatar); the first is the primary.
func (f *overlayFixture) setCast(t *testing.T, avatars ...string) {
	t.Helper()
	f.session.Cast = nil
	for i, avatar := range avatars {
		role := domain.StreamCastRolePrimary
		if i > 0 {
			role = domain.StreamCastRoleCohost
		}
		f.session.Cast = append(f.session.Cast, domain.StreamCastMember{
			AIHostID: "host-" + string(rune('1'+i)), Role: role, Position: i, AvatarCatalogID: avatar,
		})
	}
	if err := f.repo.UpdateSession(context.Background(), f.session); err != nil {
		t.Fatal(err)
	}
}

func (f *overlayFixture) manifest(t *testing.T) *domain.StudioLayoutManifest {
	t.Helper()
	manifest, err := f.uc.GetStudioLayoutManifest(context.Background(), f.token(t, "", time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestManifestCarriesChromaOnlyForALoneKeyedAvatar(t *testing.T) {
	for name, tc := range map[string]struct {
		avatars []string
		mutate  func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
		want    string
	}{
		"one cast member with a keyed avatar": {avatars: []string{"avatar-green"}, want: greenKey},
		"one cast member, avatar without key": {avatars: []string{"avatar-plain"}},
		"one cast member without an avatar":   {avatars: []string{""}},
		"two cast members, first keyed":       {avatars: []string{"avatar-green", "avatar-green"}},
		"lookup fails": {avatars: []string{"avatar-green"}, mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.AvatarChroma = &fakeAvatarChroma{err: errors.New("db down")}
		}},
		"no resolver configured": {avatars: []string{"avatar-green"}, mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.AvatarChroma = nil }},
		"avatar of another workspace": {avatars: []string{"avatar-green"}, mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.AvatarChroma = &fakeAvatarChroma{keys: map[string]string{"tenant-2/avatar-green": greenKey}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, withChroma(tc.mutate))
			f.setCast(t, tc.avatars...)
			manifest := f.manifest(t)
			if (manifest.Chroma == nil) != (tc.want == "") || (manifest.Chroma != nil && manifest.Chroma.Key != tc.want) {
				t.Fatalf("chroma = %+v, want key %q", manifest.Chroma, tc.want)
			}
			encoded, _ := json.Marshal(manifest)
			if got := strings.Contains(string(encoded), `"chroma":{"key":"`+greenKey+`"}`); got != (tc.want != "") {
				t.Fatalf("json has chroma = %v: %s", got, encoded)
			}
		})
	}
}

func TestChromaSessionGetsTheManagedLayoutWithoutAssets(t *testing.T) {
	nonP0 := func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
		o.P0Sessions, o.StudioOverlayEnabled = nil, false
	}
	for name, tc := range map[string]struct {
		avatars []string
		mutate  func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
		wantURL bool
		wantErr error
	}{
		"keyed avatar, no assets":            {avatars: []string{"avatar-green"}, wantURL: true},
		"plain avatar, no assets stays grid": {avatars: []string{"avatar-plain"}},
		"no avatar stays grid":               {avatars: []string{""}},
		"keyed avatar but layout unconfigured keeps the plain video": {avatars: []string{"avatar-green"}, mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.StudioLayoutBaseURL = ""
		}},
		"keyed avatar but bad layout url keeps the plain video": {avatars: []string{"avatar-green"}, mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.StudioLayoutBaseURL = "ftp://studio.example/x"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, withChroma(func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
				nonP0(o, r)
				if tc.mutate != nil {
					tc.mutate(o, r)
				}
			}))
			f.setCast(t, tc.avatars...)
			got, err := f.impl.managedStudioLayoutURL(context.Background(), f.session)
			if !errors.Is(err, tc.wantErr) || (got != "") != tc.wantURL {
				t.Fatalf("layout url = %q, err = %v, want url=%v err=%v", got, err, tc.wantURL, tc.wantErr)
			}
		})
	}
}

// An asset keeps failing loudly when the page is unusable: only the chroma-only reason is cosmetic.
func TestAssetSessionStillFailsWhenTheLayoutIsUnconfigured(t *testing.T) {
	f := newOverlayFixture(t, withChroma(func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
		o.P0Sessions, o.StudioLayoutBaseURL = nil, ""
	}))
	f.setCast(t, "avatar-green")
	f.attach(t, domain.RoleBackground)
	if _, err := f.impl.managedStudioLayoutURL(context.Background(), f.session); !errors.Is(err, domain.ErrStudioLayoutUnavailable) {
		t.Fatalf("err = %v, want layout unavailable", err)
	}
}

func TestChromaEgressUsesTheLayoutPageOnNonP0AndP0Sessions(t *testing.T) {
	for name, tc := range map[string]struct {
		avatar  string
		mutate  func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
		p0      bool
		wantURL bool
	}{
		"p0, keyed avatar, overlay off": {avatar: "avatar-green", p0: true, wantURL: true,
			mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false }},
		"p0, plain avatar, overlay off stays grid": {avatar: "avatar-plain", p0: true,
			mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false }},
		"p0, keyed avatar, layout unconfigured stays grid": {avatar: "avatar-green", p0: true,
			mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
				o.StudioOverlayEnabled, o.StudioLayoutBaseURL = false, ""
			}},
		"non-p0, keyed avatar": {avatar: "avatar-green", wantURL: true,
			mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false }},
		"non-p0, plain avatar stays grid": {avatar: "avatar-plain",
			mutate: func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, withChroma(func(o *LiveKitRuntimeOptions, r *fakeOverlayResolver) {
				if !tc.p0 {
					o.P0Sessions, o.MediaBinder, o.AllowDirectOutputSecrets = nil, nil, true
				}
				tc.mutate(o, r)
			}))
			f.setCast(t, tc.avatar)
			var err error
			if tc.p0 {
				err = f.startP0(t)
			} else {
				_, err = f.uc.StartEgress(context.Background(), f.session.TenantID, f.session.ID, "owner", domain.LiveKitStartEgressRequest{
					RTMPURLs: []string{"rtmps://platform.example/live/key"},
				})
			}
			if err != nil {
				t.Fatalf("the live must start, got %v", err)
			}
			if got := f.client.egressReq.CustomBaseURL != ""; got != tc.wantURL {
				t.Fatalf("custom layout used = %v, want %v", got, tc.wantURL)
			}
		})
	}
}

func TestOverlayTokenAlongsideBackgroundOrChromaKeepsTheFullLayout(t *testing.T) {
	for name, tc := range map[string]struct {
		avatar      string
		role        domain.SessionAssetRole
		attach      bool
		trackingOff bool
		wantToken   bool
		wantMinimal bool
	}{
		"nothing special: minimal overlay as before":                {avatar: "avatar-plain", wantToken: true, wantMinimal: true},
		"background asset":                                          {avatar: "avatar-plain", role: domain.RoleBackground, attach: true, wantToken: true},
		"keyed avatar":                                              {avatar: "avatar-green", wantToken: true},
		"keyed avatar and background":                               {avatar: "avatar-green", role: domain.RoleBackground, attach: true, wantToken: true},
		"background, order tracking off":                            {avatar: "avatar-plain", role: domain.RoleBackground, attach: true, trackingOff: true},
		"keyed avatar, order tracking off":                          {avatar: "avatar-green", trackingOff: true},
		"plain, order tracking off (P0 empty page stays grid-like)": {avatar: "avatar-plain", trackingOff: true, wantMinimal: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, withChroma(nil))
			f.setCast(t, tc.avatar)
			if tc.attach {
				f.attach(t, tc.role)
			}
			f.resolver.state.Enabled = !tc.trackingOff
			manifest := f.manifest(t)
			if (manifest.OverlayToken != "") != tc.wantToken || manifest.Minimal != tc.wantMinimal {
				t.Fatalf("overlay_token set = %v, minimal = %v; want %v, %v", manifest.OverlayToken != "", manifest.Minimal, tc.wantToken, tc.wantMinimal)
			}
			if tc.wantToken {
				if overlay, err := f.uc.GetStudioOverlay(context.Background(), manifest.OverlayToken); err != nil || overlay.Code == nil || *overlay.Code != "A01" {
					t.Fatalf("overlay = %+v, err = %v", overlay, err)
				}
			}
		})
	}
}
