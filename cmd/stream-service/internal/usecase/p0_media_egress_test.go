package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type p0Flag bool

func (f p0Flag) IsFacebookP0(context.Context, string, string) (bool, error) { return bool(f), nil }

func p0EgressUsecase(t *testing.T, p0 bool, allowDirect bool) (domain.LiveKitRuntimeUsecase, *fakeLiveKitClient, *domain.StreamSession, *fakePlatform) {
	t.Helper()
	now := time.Date(2026, 9, 30, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	session := createRuntimeTestSession(t, repo, now, domain.StatusPreparing)
	client := &fakeLiveKitClient{}
	platform := &fakePlatform{binding: domain.MediaLiveBinding{State: domain.MediaPlatformBindingBound, DestinationID: "dest-1"}}
	uc := NewLiveKitRuntimeUsecase(repo, client, LiveKitRuntimeOptions{
		Clock: fixedClock{now: now}, AllowDirectOutputSecrets: allowDirect,
		RoomResolver:        fakeAIRuntimeRoomResolver{roomName: "rt-1"},
		DestinationResolver: &fakeBroadcastDestinationResolver{urls: []string{"rtmps://live-api-s.facebook.com:443/rtmp/KEY"}},
		P0Sessions:          p0Flag(p0), MediaBinder: platform,
	})
	return uc, client, session, platform
}

func TestP0EgressRejectsDirectSecretsEvenWhenCompatibilitySwitchIsOn(t *testing.T) {
	uc, client, s, _ := p0EgressUsecase(t, true, true)
	for name, req := range map[string]domain.LiveKitStartEgressRequest{
		"rtmp urls":      {RTMPURLs: []string{"rtmps://evil.example/live/k"}},
		"stream outputs": {StreamOutputs: []domain.LiveKitStreamOutput{{Protocol: "rtmp", URLs: []string{"rtmps://evil.example/k"}}}},
		"storage":        {FileOutput: &domain.LiveKitFileOutput{Storage: &domain.LiveKitStorageOptions{}}},
	} {
		if _, err := uc.StartEgress(context.Background(), s.TenantID, s.ID, "owner", req); !errors.Is(err, domain.ErrDirectOutputSecretsDisabled) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if client.startCalls != 0 {
		t.Fatal("egress started")
	}
}

func TestP0OwnerStartEgressIsServerOrchestratedOnly(t *testing.T) {
	uc, client, s, _ := p0EgressUsecase(t, true, false)
	_, err := uc.StartEgress(context.Background(), s.TenantID, s.ID, "owner", domain.LiveKitStartEgressRequest{DestinationIDs: []string{"dest-1"}})
	if !errors.Is(err, domain.ErrServerOrchestratedEgress) || client.startCalls != 0 {
		t.Fatalf("err=%v starts=%d", err, client.startCalls)
	}
	if _, err := uc.UpdateEgressStream(context.Background(), s.TenantID, s.ID, "owner", "EG_test", domain.LiveKitUpdateStreamRequest{AddDestinationIDs: []string{"dest-2"}}); !errors.Is(err, domain.ErrServerOrchestratedEgress) {
		t.Fatalf("update stream err = %v", err)
	}
}

func TestP0MediaEgressUsesBindingDestinationAndProfile(t *testing.T) {
	uc, client, s, _ := p0EgressUsecase(t, true, false)
	starter := uc.(MediaEgressStarter)
	info, err := starter.StartMediaEgress(context.Background(), s.TenantID, s.ID, "dest-1")
	if err != nil || info.EgressID == "" {
		t.Fatalf("err=%v info=%+v", err, info)
	}
	r := client.egressReq
	if r.RoomName != "rt-1" || r.Layout != "grid" || r.CustomBaseURL != "" {
		t.Fatalf("room/layout = %q/%q/%q", r.RoomName, r.Layout, r.CustomBaseURL)
	}
	if r.VideoWidth != 1080 || r.VideoHeight != 1920 || r.KeyFrameIntervalSec != 2 || r.AudioCodec != "AAC" {
		t.Fatalf("profile = %+v", r)
	}
	if len(r.StreamOutputs) != 1 || len(r.StreamOutputs[0].URLs) != 1 {
		t.Fatalf("outputs = %+v", r.StreamOutputs)
	}
}

func TestP0MediaEgressRefusesForeignDestinationAndNonP0(t *testing.T) {
	uc, client, s, platform := p0EgressUsecase(t, true, false)
	starter := uc.(MediaEgressStarter)
	platform.binding.DestinationID = "dest-other" // binding is not the requested destination
	if _, err := starter.StartMediaEgress(context.Background(), s.TenantID, s.ID, "dest-1"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("foreign destination err = %v", err)
	}
	platform.binding = domain.MediaLiveBinding{State: domain.MediaPlatformBindingBound, DestinationID: "dest-1"}
	nonP0, client2, s2, _ := p0EgressUsecase(t, false, false)
	if _, err := nonP0.(MediaEgressStarter).StartMediaEgress(context.Background(), s2.TenantID, s2.ID, "dest-1"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("non-P0 err = %v", err)
	}
	if client.startCalls != 0 || client2.startCalls != 0 {
		t.Fatal("egress started")
	}
}

func TestP0MediaEgressDuplicateStartReusesActiveEgress(t *testing.T) {
	uc, client, s, _ := p0EgressUsecase(t, true, false)
	client.listItems = []*lkproto.EgressInfo{{
		EgressId: "EG_existing", RoomName: "rt-1", Status: lkproto.EgressStatus_EGRESS_ACTIVE,
		Request: &lkproto.EgressInfo_RoomComposite{RoomComposite: &lkproto.RoomCompositeEgressRequest{
			StreamOutputs: []*lkproto.StreamOutput{{Urls: []string{"rtmps://x"}}}}},
	}}
	info, err := uc.(MediaEgressStarter).StartMediaEgress(context.Background(), s.TenantID, s.ID, "dest-1")
	if err != nil || info.EgressID != "EG_existing" || client.startCalls != 0 {
		t.Fatalf("err=%v info=%+v starts=%d", err, info, client.startCalls)
	}
}

func TestNonP0EgressBehaviorIsUnchanged(t *testing.T) {
	uc, client, s, _ := p0EgressUsecase(t, false, true)
	if _, err := uc.StartEgress(context.Background(), s.TenantID, s.ID, "owner", domain.LiveKitStartEgressRequest{RTMPURLs: []string{"rtmps://x/live/k"}}); err != nil || client.startCalls != 1 {
		t.Fatalf("err=%v starts=%d", err, client.startCalls)
	}
}

// ---- READY / GoLive gating in the stream usecase ----

type gateDouble struct {
	applies          bool
	cleaned          bool
	prepareErr       error
	prepared, faults int
}

func (g *gateDouble) Applies(context.Context, string, string) (bool, error) { return g.applies, nil }
func (g *gateDouble) PrepareGoLive(context.Context, string, string) error {
	g.prepared++
	return g.prepareErr
}
func (g *gateDouble) MediaLive(context.Context, string, string, string) bool { return !g.cleaned }
func (g *gateDouble) FaultCleanup(context.Context, string, string, string)   { g.faults++ }

func p0ReadinessWithMedia(media bool) domain.RuntimeReadiness {
	r := facebookReadiness() // 012: Facebook READY/GoLive also need a verified Live binding
	if media {
		r.RuntimeMetadata[executioncontract.MediaReadinessKey] = map[string]any{"generation": "gen-1", "runtime_session_id": "rt-1", "readiness_id": "mr:x"}
	}
	return r
}

func gatedUsecase(t *testing.T, readiness domain.RuntimeReadiness, gate domain.MediaGoLiveGate) (domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)
	repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: readiness}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}, MediaGate: gate})
	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return uc, session
}

func TestReadyWithoutMediaIsRefusedForFacebookP0AndOwnerCannotBypass(t *testing.T) {
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(false), &gateDouble{})
	if _, err := uc.MarkReady(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrMediaReadinessRequired) {
		t.Fatalf("MarkReady err = %v", err)
	}
	if _, err := uc.ConfirmRuntimeReady(context.Background(), s.TenantID, s.ID, domain.RuntimeCallback{Generation: "gen-1"}); !errors.Is(err, domain.ErrMediaReadinessRequired) {
		t.Fatalf("ConfirmRuntimeReady err = %v", err)
	}
}

func TestReadyWithMediaReadinessSucceedsAndDisabledGateChangesNothing(t *testing.T) {
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(true), &gateDouble{})
	if got, err := uc.MarkReady(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil || got.Status != domain.StatusReady {
		t.Fatalf("got=%v err=%v", got, err)
	}
	off, s2 := gatedUsecase(t, p0ReadinessWithMedia(false), nil) // gate off: behaves as before
	if got, err := off.MarkReady(context.Background(), s2.TenantID, s2.ID, "owner-1", domain.TransitionRequest{}); err != nil || got.Status != domain.StatusReady {
		t.Fatalf("flag off: got=%v err=%v", got, err)
	}
}

func TestGoLiveRunsGatePublishesOnlyFromReadyAndCleansUpOnTransitionFailure(t *testing.T) {
	gate := &gateDouble{applies: true}
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(true), gate)
	// preparing: never publish.
	if _, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrInvalidStatusTransition) || gate.prepared != 0 {
		t.Fatalf("err=%v prepared=%d", err, gate.prepared)
	}
	if _, err := uc.MarkReady(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	gate.prepareErr = domain.ErrMediaRecheckFailed
	if _, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrMediaRecheckFailed) || gate.faults != 0 {
		t.Fatalf("err=%v faults=%d", err, gate.faults)
	}
	gate.prepareErr = nil
	// 012 binding gate kept: a client-supplied Live id is a 403, raised BEFORE anything is published.
	before := gate.prepared
	if _, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{ExternalSessionID: "client-supplied"}); !errors.Is(err, domain.ErrPlatformBindingDenied) || gate.prepared != before || gate.faults != 0 {
		t.Fatalf("client live id: err=%v prepared=%d faults=%d", err, gate.prepared, gate.faults)
	}
	got, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || got.Status != domain.StatusLive || got.ExternalSessionID == "client-supplied" || gate.prepared != 2 {
		t.Fatalf("got=%+v err=%v prepared=%d", got, err, gate.prepared)
	}
}

func TestGoLiveTransitionFailureAfterPublishRunsFaultCleanup(t *testing.T) {
	gate := &gateDouble{applies: true}
	uc, s := gatedUsecase(t, p0ReadinessWithMedia(true), gate)
	if _, err := uc.MarkReady(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); err != nil {
		t.Fatal(err)
	}
	// The media readiness disappears between publish and the locked transition.
	repo := uc.(*streamUsecase).repo.(*gatedRepo)
	repo.readiness = p0ReadinessWithMedia(false)
	if _, err := uc.GoLive(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrMediaReadinessRequired) {
		t.Fatalf("err = %v", err)
	}
	if gate.prepared != 1 || gate.faults != 1 {
		t.Fatalf("prepared=%d faults=%d, want publish then fault cleanup", gate.prepared, gate.faults)
	}
}
