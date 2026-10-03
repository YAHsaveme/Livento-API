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

// P0-FB-020: the definitive "the Live is gone" classification, and the read-only media health the
// API failure supervisor consumes.

// Supervisor flag off: a READY stream is never failed by the callback, even with dead evidence
// (exactly the behavior before P0-FB-020).
func TestFailFromRuntimeKeepsReadyUntouchedWhenTheSupervisorIsOff(t *testing.T) {
	dead := rescueReadiness()
	dead.RuntimeMetadata[executioncontract.MetaTerminalPhase] = "failed"
	dead.RuntimeMetadata[executioncontract.MetaTerminalGeneration] = "gen-1"
	_, _, _, uc, session := newRescueUsecase(t, dead, domain.StatusReady)
	if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: "execution_failed"}); err == nil {
		t.Fatal("with the flag off a READY stream must not be failed")
	}
}

func platformIntervals(t *testing.T, h *joinHarness) []domain.MediaInterval {
	t.Helper()
	all, err := h.repo.ListMediaIntervals(context.Background(), domain.MediaIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.MediaInterval
	for _, i := range all {
		if i.Source == domain.MediaSourcePlatform {
			out = append(out, i)
		}
	}
	return out
}

func TestLiveEndedExternallyIsRecordedOnlyForADefinitiveAnswer(t *testing.T) {
	cases := []struct {
		name      string
		healthErr error
		binding   domain.MediaLiveBinding
		bindErr   error
		want      bool
	}{
		{"conflict and the binding says ended", &upstreamError{Status: 409, Code: "FACEBOOK_LIVE_STATE_INCOMPATIBLE"}, domain.MediaLiveBinding{State: "ended"}, nil, true},
		{"conflict and the binding says failed", &upstreamError{Status: 409, Code: "FACEBOOK_LIVE_STATE_INCOMPATIBLE"}, domain.MediaLiveBinding{State: "failed"}, nil, true},
		{"conflict and the provider status is VOD", &upstreamError{Status: 409}, domain.MediaLiveBinding{State: "published", ProviderStatus: "vod"}, nil, true},
		{"not found and the binding is gone too", &upstreamError{Status: 404, Code: "FACEBOOK_LIVE_BINDING_NOT_FOUND"}, domain.MediaLiveBinding{}, &upstreamError{Status: 404}, true},
		{"conflict while the binding is still published", &upstreamError{Status: 409}, domain.MediaLiveBinding{State: "published", ProviderStatus: "LIVE_NOW"}, nil, false},
		{"conflict while the binding is being reconciled", &upstreamError{Status: 409}, domain.MediaLiveBinding{State: "reconciliation_required"}, nil, false},
		{"provider outage", &upstreamError{Status: 502, Code: "FACEBOOK_LIVE_PROVIDER_ERROR"}, domain.MediaLiveBinding{State: "ended"}, nil, false},
		{"plain transport failure", errBoom, domain.MediaLiveBinding{State: "ended"}, nil, false},
		{"timeout", context.DeadlineExceeded, domain.MediaLiveBinding{State: "ended"}, nil, false},
		{"conflict but the binding cannot be read", &upstreamError{Status: 409}, domain.MediaLiveBinding{}, errBoom, false},
		{"conflict and the binding read is a 503", &upstreamError{Status: 409}, domain.MediaLiveBinding{}, &upstreamError{Status: 503}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := liveHarness(t)
			h.cfg.LiveGoneDetection = true
			h.rebuild()
			h.platform.mu.Lock()
			h.platform.healthErr, h.platform.binding, h.platform.bindErr = tc.healthErr, tc.binding, tc.bindErr
			h.platform.mu.Unlock()
			h.tick()
			intervals := platformIntervals(t, h)
			got := len(intervals) == 1 && intervals[0].Reason == domain.MediaReasonLiveEndedExternally && intervals[0].EndedAt == nil
			if got != tc.want {
				t.Fatalf("live_ended_externally recorded = %v, want %v (%+v)", got, tc.want, intervals)
			}
			if !tc.want && len(intervals) != 0 {
				t.Fatalf("an unknown answer must change no interval: %+v", intervals)
			}
		})
	}
}

// Flag off: a definitive answer is ignored exactly as before P0-FB-020.
func TestLiveEndedExternallyIsNotRecordedWhenTheSupervisorIsOff(t *testing.T) {
	h := liveHarness(t)
	h.platform.mu.Lock()
	h.platform.healthErr, h.platform.binding.State = &upstreamError{Status: 409}, "ended"
	h.platform.mu.Unlock()
	h.tick()
	if intervals := platformIntervals(t, h); len(intervals) != 0 {
		t.Fatalf("flag off must record nothing: %+v", intervals)
	}
}

func TestLiveEndedExternallyClosesWhenTheLiveIsReadableAgain(t *testing.T) {
	h := liveHarness(t)
	h.cfg.LiveGoneDetection = true
	h.rebuild()
	h.platform.mu.Lock()
	h.platform.healthErr, h.platform.binding.State = &upstreamError{Status: 409}, "ended"
	h.platform.mu.Unlock()
	h.tick()
	h.tick() // idempotent: still one open interval
	if intervals := platformIntervals(t, h); len(intervals) != 1 || intervals[0].EndedAt != nil {
		t.Fatalf("intervals = %+v", intervals)
	}
	h.platform.mu.Lock()
	h.platform.healthErr, h.platform.binding.State = nil, "published"
	h.platform.mu.Unlock()
	h.clock.Advance(10 * time.Second)
	h.tick()
	if intervals := platformIntervals(t, h); len(intervals) != 1 || intervals[0].EndedAt == nil {
		t.Fatalf("a readable Live must close the interval: %+v", intervals)
	}
}

func TestMediaHealthReportsOpenIntervalsStalePlatformAndCleanupReadOnly(t *testing.T) {
	h := liveHarness(t)
	ctx := context.Background()
	row := h.repo.only(t)

	view, err := h.join.MediaHealth(ctx, testTenant, testSession, row.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if view.Generation != row.Generation || len(view.Unusable) != 0 || view.PlatformUnknownSince != nil {
		t.Fatalf("a healthy fresh Live reports nothing: %+v", view)
	}

	// an egress zombie opens a media interval; the platform stops answering
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_FAILED, lkproto.StreamInfo_FAILED)
	h.tick()
	lastOK := h.clock.Now()
	h.platform.mu.Lock()
	h.platform.healthErr = errBoom
	h.platform.mu.Unlock()
	h.clock.Advance(2 * time.Minute)
	h.tick()
	before := len(h.repo.all())
	view, err = h.join.MediaHealth(ctx, testTenant, testSession, row.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Unusable) == 1 && (view.Unusable[0].LastObservedAt == nil || h.clock.Now().Sub(*view.Unusable[0].LastObservedAt) > time.Minute) {
		t.Fatalf("the provider observation time must be carried: %+v", view.Unusable[0])
	}
	if len(view.Unusable) != 1 || view.Unusable[0].Source != domain.MediaSourceMedia || view.Unusable[0].Reason != domain.MediaReasonEgressNotActive || view.Unusable[0].EndedAt != nil {
		t.Fatalf("the open media interval must be reported: %+v", view.Unusable)
	}
	if view.PlatformUnknownSince == nil || view.PlatformUnknownSince.After(lastOK) || lastOK.Sub(*view.PlatformUnknownSince) > time.Minute {
		t.Fatalf("a stale platform must report the last time it was good: %v (last ok %v)", view.PlatformUnknownSince, lastOK)
	}
	if view.State == "" || view.Cleanup.Refs == nil {
		t.Fatalf("state and cleanup must be carried: %+v", view)
	}
	if len(h.repo.all()) != before {
		t.Fatal("reading media health must not change anything")
	}

	// a closed interval is not reported
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	h.platform.mu.Lock()
	h.platform.healthErr = nil
	h.platform.mu.Unlock()
	h.tick()
	view, _ = h.join.MediaHealth(ctx, testTenant, testSession, row.Generation)
	if len(view.Unusable) != 0 || view.PlatformUnknownSince != nil {
		t.Fatalf("recovered: %+v", view)
	}

	if _, err := h.join.MediaHealth(ctx, testTenant, testSession, "another-generation"); !errors.Is(err, domain.ErrMediaSessionNotFound) {
		t.Fatalf("an unknown generation: %v", err)
	}
	if _, err := h.join.MediaHealth(ctx, "another-tenant", testSession, row.Generation); !errors.Is(err, domain.ErrMediaSessionNotFound) {
		t.Fatalf("another tenant must not read this row: %v", err)
	}
}

func TestMediaHealthNeverReportsPlatformUnknownBeforeALiveIsPublished(t *testing.T) {
	h := newJoinHarness(t)
	row := h.toReady()
	h.clock.Advance(time.Hour)
	view, err := h.join.MediaHealth(context.Background(), testTenant, testSession, row.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if view.PlatformUnknownSince != nil {
		t.Fatal("an unpublished Live has no platform to be unknown about")
	}
}

func TestMediaHealthSanitizesIntervalReasons(t *testing.T) {
	if safeIntervalReason("avatar_avatar_missing") != "avatar_avatar_missing" || safeIntervalReason(domain.MediaReasonIngestUnhealthy) != domain.MediaReasonIngestUnhealthy {
		t.Fatal("known reasons must pass")
	}
	if got := safeIntervalReason("https://facebook.example/rtmp/stream-key-123"); got != "unknown" {
		t.Fatalf("an unexpected reason must never leak: %q", got)
	}
}

// The Report #42 limitation: a pre-live Runtime loss can fail a READY session once the API holds
// dead evidence for the current generation; an alive one is still refused.
func TestFailFromRuntimeFailsAReadyP0StreamOnlyWhenExecutionDead(t *testing.T) {
	cb := domain.RuntimeCallback{Generation: "gen-1", Reason: "execution_failed"}
	on := Options{SupervisorEnabled: true}
	newRescueUsecase := func(t *testing.T, r domain.RuntimeReadiness, s domain.StreamStatus) (*gatedRepo, *recordingPublisher, *recordingEngine, domain.StreamUsecase, *domain.StreamSession) {
		return newRescueUsecaseOpts(t, r, s, on)
	}
	_, _, _, uc, session := newRescueUsecase(t, rescueReadiness(), domain.StatusReady)
	if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, cb); err == nil {
		t.Fatal("an alive READY stream must not be failed by the callback")
	}
	dead := rescueReadiness()
	dead.RuntimeMetadata[executioncontract.MetaTerminalPhase] = "failed"
	dead.RuntimeMetadata[executioncontract.MetaTerminalGeneration] = "gen-1"
	_, _, _, uc, session = newRescueUsecase(t, dead, domain.StatusReady)
	got, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, cb)
	if err != nil || got.Status != domain.StatusFailed {
		t.Fatalf("a dead READY execution must fail the stream: %+v %v", got, err)
	}
	// dead evidence of ANOTHER generation never fails it
	stale := rescueReadiness()
	stale.RuntimeMetadata[executioncontract.MetaTerminalPhase] = "failed"
	stale.RuntimeMetadata[executioncontract.MetaTerminalGeneration] = "gen-0"
	_, _, _, uc, session = newRescueUsecase(t, stale, domain.StatusReady)
	if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, cb); err == nil {
		t.Fatal("dead evidence of an older generation must not fail the current one")
	}
	// ENDING is still never failed by this callback for a rescue P0 stream
	_, _, _, uc, session = newRescueUsecase(t, dead, domain.StatusEnding)
	if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, cb); err == nil {
		t.Fatal("an ending stream is not failed through this path")
	}
}
