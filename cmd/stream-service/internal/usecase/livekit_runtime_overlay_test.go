package usecase

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// 32 chars, the minimum the signer accepts; a fixture, not a credential.
var overlayTestSigningKey = strings.Repeat("ab", 16)

type fakeOverlayResolver struct {
	state   domain.StudioOverlayState
	err     error
	calls   atomic.Int32
	release chan struct{}
}

func (f *fakeOverlayResolver) ResolveOverlay(context.Context, string, string) (domain.StudioOverlayState, error) {
	f.calls.Add(1)
	if f.release != nil {
		<-f.release
	}
	return f.state, f.err
}

// rejectCustomLayoutClient fails every start that carries a custom layout, like LiveKit refusing the page.
type rejectCustomLayoutClient struct {
	*fakeLiveKitClient
	err   error
	calls []string
}

func (c *rejectCustomLayoutClient) StartRoomCompositeEgress(ctx context.Context, req liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	c.calls = append(c.calls, req.CustomBaseURL)
	if req.CustomBaseURL != "" {
		return nil, c.err
	}
	return c.fakeLiveKitClient.StartRoomCompositeEgress(ctx, req)
}

type mutableClock struct{ now time.Time }

func (c *mutableClock) Now() time.Time { return c.now }

type overlayFixture struct {
	uc       domain.LiveKitRuntimeUsecase
	impl     *liveKitRuntimeUsecase
	client   *fakeLiveKitClient
	resolver *fakeOverlayResolver
	session  *domain.StreamSession
	repo     *memoryRepo
	assets   *memoryAssetRepo
	clock    *mutableClock
}

func newOverlayFixture(t *testing.T, mutate func(*LiveKitRuntimeOptions, *fakeOverlayResolver)) *overlayFixture {
	t.Helper()
	clock := &mutableClock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)}
	repo := newMemoryRepo()
	assets := newMemoryAssetRepo()
	session := createRuntimeTestSession(t, repo, clock.now, domain.StatusPreparing)
	client := &fakeLiveKitClient{}
	resolver := &fakeOverlayResolver{state: domain.StudioOverlayState{Enabled: true, Code: "A01", Seq: 12}}
	opts := LiveKitRuntimeOptions{
		Clock: clock, Assets: assets, LayoutStorage: fakeLayoutStorage{},
		RoomResolver:        fakeAIRuntimeRoomResolver{roomName: "rt-1"},
		DestinationResolver: &fakeBroadcastDestinationResolver{urls: []string{"rtmps://live-api-s.facebook.com:443/rtmp/KEY"}},
		StudioLayoutBaseURL: "https://studio.example/studio-layout.html", StudioLayoutSigningSecret: overlayTestSigningKey,
		StudioOverlayEnabled: true, OverlayResolver: resolver,
		P0Sessions: p0Flag(true), MediaBinder: &fakePlatform{binding: domain.MediaLiveBinding{State: domain.MediaPlatformBindingBound, DestinationID: "dest-1"}},
	}
	if mutate != nil {
		mutate(&opts, resolver)
	}
	uc := NewLiveKitRuntimeUsecase(repo, client, opts)
	return &overlayFixture{uc: uc, impl: uc.(*liveKitRuntimeUsecase), client: client, resolver: resolver, session: session, repo: repo, assets: assets, clock: clock}
}

func (f *overlayFixture) startP0(t *testing.T) error {
	t.Helper()
	_, err := f.uc.(MediaEgressStarter).StartMediaEgress(context.Background(), f.session.TenantID, f.session.ID, "dest-1")
	return err
}

func (f *overlayFixture) token(t *testing.T, scope string, ttl time.Duration) string {
	t.Helper()
	token, err := f.impl.signStudioLayoutToken(studioLayoutTokenClaims{
		TenantID: f.session.TenantID, StreamSessionID: f.session.ID, ExpiresAt: f.clock.now.Add(ttl).Unix(), Scope: scope,
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestOverlayFlagOffKeepsTodaysBehaviour(t *testing.T) {
	f := newOverlayFixture(t, func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioOverlayEnabled = false })
	if err := f.startP0(t); err != nil {
		t.Fatal(err)
	}
	if f.client.egressReq.CustomBaseURL != "" || f.client.egressReq.Layout != "grid" {
		t.Fatalf("flag off must keep the default grid, got layout %q url %q", f.client.egressReq.Layout, f.client.egressReq.CustomBaseURL)
	}
	manifest, err := f.uc.GetStudioLayoutManifest(context.Background(), f.token(t, "", time.Minute))
	if err != nil || manifest.Minimal || manifest.OverlayToken != "" {
		t.Fatalf("manifest = %+v, err = %v", manifest, err)
	}
	if f.resolver.calls.Load() != 0 {
		t.Fatal("ai-connector was called with the flag off")
	}
	if _, err := f.uc.GetStudioOverlay(context.Background(), f.token(t, "overlay", time.Minute)); !errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
		t.Fatalf("overlay endpoint with the flag off: %v", err)
	}
}

func TestOverlayOnP0SessionUsesCustomLayoutAndMintsScopedToken(t *testing.T) {
	f := newOverlayFixture(t, nil)
	if err := f.startP0(t); err != nil {
		t.Fatal(err)
	}
	layout, err := url.Parse(f.client.egressReq.CustomBaseURL)
	if err != nil || layout.Host != "studio.example" || !strings.HasPrefix(layout.Query().Get("manifest"), "/api/v1/studio-layout/") {
		t.Fatalf("custom base url = %q (%v)", f.client.egressReq.CustomBaseURL, err)
	}
	manifestToken := strings.TrimPrefix(layout.Query().Get("manifest"), "/api/v1/studio-layout/")
	manifest, err := f.uc.GetStudioLayoutManifest(context.Background(), manifestToken)
	if err != nil || !manifest.Minimal || manifest.OverlayToken == "" {
		t.Fatalf("manifest = %+v, err = %v", manifest, err)
	}
	overlay, err := f.uc.GetStudioOverlay(context.Background(), manifest.OverlayToken)
	if err != nil || overlay.V != 1 || overlay.Code == nil || *overlay.Code != "A01" || overlay.Seq != 12 {
		t.Fatalf("overlay = %+v, err = %v", overlay, err)
	}
	// The overlay token is not a manifest token and the manifest token is not an overlay token.
	if _, err := f.uc.GetStudioLayoutManifest(context.Background(), manifest.OverlayToken); !errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
		t.Fatalf("overlay token opened the manifest: %v", err)
	}
	if _, err := f.uc.GetStudioOverlay(context.Background(), manifestToken); !errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
		t.Fatalf("manifest token opened the overlay: %v", err)
	}
}

func TestOverlayAppliesDecisionTable(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*LiveKitRuntimeOptions, *fakeOverlayResolver)
		want   bool
	}{
		"flag on, session tracking on": {nil, true},
		"session tracking off":         {func(_ *LiveKitRuntimeOptions, r *fakeOverlayResolver) { r.state.Enabled = false }, false},
		"ai-connector down":            {func(_ *LiveKitRuntimeOptions, r *fakeOverlayResolver) { r.err = errors.New("down") }, false},
		"no resolver configured":       {func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.OverlayResolver = nil }, false},
		"tenant not in allowlist": {func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.StudioOverlayTenantAllowlist = []string{"other"}
		}, false},
		"tenant in allowlist": {func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.StudioOverlayTenantAllowlist = []string{" tenant-1 ", ""}
		}, true},
		"allowlist of blanks means no filter": {func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) {
			o.StudioOverlayTenantAllowlist = []string{"", " "}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, tc.mutate)
			if got := f.impl.overlayApplies(context.Background(), f.session); got != tc.want {
				t.Fatalf("overlayApplies = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOverlayPollTable(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate   func(*overlayFixture)
		scope    string
		advance  time.Duration
		token    func(*overlayFixture) string
		wantErr  bool
		wantCode string
		wantSeq  int64
	}{
		"shows the code":                     {scope: "overlay", wantCode: "A01", wantSeq: 12},
		"hidden when ai-connector says none": {scope: "overlay", mutate: func(f *overlayFixture) { f.resolver.state.Code = "" }, wantSeq: 12},
		"hidden when tracking is off":        {scope: "overlay", mutate: func(f *overlayFixture) { f.resolver.state.Enabled = false }},
		"hidden when ai-connector fails":     {scope: "overlay", mutate: func(f *overlayFixture) { f.resolver.err = errors.New("timeout") }},
		"hidden when the session ended": {scope: "overlay", mutate: func(f *overlayFixture) {
			f.session.Status = domain.StatusEnded
			if err := f.repo.UpdateSession(context.Background(), f.session); err != nil {
				t.Fatal(err)
			}
		}},
		"expired token is a 404":        {scope: "overlay", advance: studioOverlayTokenTTL + time.Second, wantErr: true},
		"manifest-scope token is a 404": {scope: "", wantErr: true},
		"foreign scope token is a 404":  {scope: "other", wantErr: true},
		"garbage token is a 404":        {scope: "overlay", token: func(*overlayFixture) string { return "not-a-token" }, wantErr: true},
		"session of another tenant is hidden": {scope: "overlay", token: func(f *overlayFixture) string {
			token, _ := f.impl.signStudioLayoutToken(studioLayoutTokenClaims{TenantID: "tenant-2", StreamSessionID: f.session.ID, ExpiresAt: f.clock.now.Add(time.Hour).Unix(), Scope: "overlay"})
			return token
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, nil)
			token := f.token(t, tc.scope, studioOverlayTokenTTL)
			if tc.token != nil {
				token = tc.token(f)
			}
			if tc.mutate != nil {
				tc.mutate(f)
			}
			f.clock.now = f.clock.now.Add(tc.advance)
			got, err := f.uc.GetStudioOverlay(context.Background(), token)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrStudioLayoutTokenInvalid) {
					t.Fatalf("err = %v, want token invalid", err)
				}
				return
			}
			if err != nil || got.V != 1 || got.Seq != tc.wantSeq {
				t.Fatalf("got %+v, err %v", got, err)
			}
			if (tc.wantCode == "") != (got.Code == nil) || (got.Code != nil && *got.Code != tc.wantCode) {
				t.Fatalf("code = %v, want %q", got.Code, tc.wantCode)
			}
		})
	}
}

func TestOverlayPollCoalescesConcurrentRequestsIntoOneAIConnectorCall(t *testing.T) {
	f := newOverlayFixture(t, nil)
	f.resolver.release = make(chan struct{})
	token := f.token(t, "overlay", time.Hour)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := f.uc.GetStudioOverlay(context.Background(), token); err != nil || got.Code == nil {
				t.Errorf("got %+v, err %v", got, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(f.resolver.release)
	wg.Wait()
	if n := f.resolver.calls.Load(); n != 1 {
		t.Fatalf("ai-connector calls = %d, want 1", n)
	}
}

func TestOverlayEgressFallsBackToGridWhenLiveKitRejectsTheCustomLayout(t *testing.T) {
	f := newOverlayFixture(t, nil)
	wrapped := &rejectCustomLayoutClient{fakeLiveKitClient: f.client, err: errors.New("invalid layout url")}
	f.impl.client = wrapped
	if err := f.startP0(t); err != nil {
		t.Fatalf("the live must start on the grid, got %v", err)
	}
	if len(wrapped.calls) != 2 || wrapped.calls[0] == "" || wrapped.calls[1] != "" {
		t.Fatalf("start attempts (custom layout urls) = %q, want custom then grid", wrapped.calls)
	}
}

func TestOverlayEgressDoesNotRetryAnAmbiguousStartFailure(t *testing.T) {
	f := newOverlayFixture(t, nil)
	wrapped := &rejectCustomLayoutClient{fakeLiveKitClient: f.client, err: liventoLiveKit.ErrEgressStartFailed}
	f.impl.client = wrapped
	_ = f.startP0(t) // an egress may already exist, so a second start would be unsafe
	if len(wrapped.calls) != 1 {
		t.Fatalf("start attempts = %q, want exactly one", wrapped.calls)
	}
}

func TestOverlayEgressKeepsGridWhenTheLayoutUrlCannotBeBuilt(t *testing.T) {
	for name, mutate := range map[string]func(*LiveKitRuntimeOptions, *fakeOverlayResolver){
		"no layout base url": func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioLayoutBaseURL = "" },
		"no layout storage":  func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.LayoutStorage = nil },
		"no signing secret":  func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.StudioLayoutSigningSecret = "" },
		"no asset repo":      func(o *LiveKitRuntimeOptions, _ *fakeOverlayResolver) { o.Assets = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, mutate)
			if err := f.startP0(t); err != nil {
				t.Fatalf("the live must start on the grid, got %v", err)
			}
			if f.client.egressReq.CustomBaseURL != "" || f.client.startCalls != 1 {
				t.Fatalf("custom url %q, starts %d", f.client.egressReq.CustomBaseURL, f.client.startCalls)
			}
		})
	}
}

func TestOverlaySessionWithoutTrackingKeepsGrid(t *testing.T) {
	f := newOverlayFixture(t, func(_ *LiveKitRuntimeOptions, r *fakeOverlayResolver) { r.state.Enabled = false })
	if err := f.startP0(t); err != nil {
		t.Fatal(err)
	}
	if f.client.egressReq.CustomBaseURL != "" {
		t.Fatalf("custom url %q for a session without order tracking", f.client.egressReq.CustomBaseURL)
	}
}

func (f *overlayFixture) attach(t *testing.T, role domain.SessionAssetRole) {
	t.Helper()
	artifact := &domain.GenerationArtifact{
		ID: "asset-1", TenantID: f.session.TenantID, Type: domain.ArtifactTypeImage,
		StorageKey: "studio/tenant-1/asset-1/source.webp", Status: domain.ArtifactStatusReady,
		Metadata: map[string]any{"source": "studio_upload", "file_name": "bg.webp"},
	}
	if err := f.assets.CreateArtifact(context.Background(), artifact); err != nil {
		t.Fatal(err)
	}
	if err := f.assets.AttachAsset(context.Background(), &domain.SessionAssetAttachment{
		ID: "attachment-1", TenantID: f.session.TenantID, SessionID: f.session.ID, ArtifactID: artifact.ID, Artifact: artifact, Role: role,
	}); err != nil {
		t.Fatal(err)
	}
}

// A composition asset keeps the full layout (background, avatar) and the card goes on top (overlay_token, not minimal);
// the P0 egress still uses the minimal overlay layout only for a session with no asset.
func TestOverlayLayoutForSessionsWithAndWithoutCompositionAssets(t *testing.T) {
	for name, tc := range map[string]struct {
		role        domain.SessionAssetRole
		attach      bool
		wantOverlay bool
	}{
		"no asset, flag on":   {wantOverlay: true},
		"background asset":    {role: domain.RoleBackground, attach: true},
		"overlay asset":       {role: domain.RoleOverlay, attach: true},
		"primary video asset": {role: domain.RolePrimaryVideo, attach: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOverlayFixture(t, nil)
			if tc.attach {
				f.attach(t, tc.role)
			}
			manifest, err := f.uc.GetStudioLayoutManifest(context.Background(), f.token(t, "", time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if manifest.Minimal != tc.wantOverlay || manifest.OverlayToken == "" {
				t.Fatalf("manifest minimal=%v overlay_token set=%v, want minimal=%v and a token", manifest.Minimal, manifest.OverlayToken != "", tc.wantOverlay)
			}
			if err := f.startP0(t); err != nil {
				t.Fatal(err)
			}
			if got := f.client.egressReq.CustomBaseURL != ""; got != tc.wantOverlay {
				t.Fatalf("custom layout used = %v, want %v", got, tc.wantOverlay)
			}
		})
	}
}
