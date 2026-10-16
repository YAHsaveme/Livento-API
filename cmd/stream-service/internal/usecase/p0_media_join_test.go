package usecase

import (
	"context"
	"errors"
	"github.com/twitchtv/twirp"
	"strings"
	"sync"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func TestMediaJoinProducesReadinessBeforeReady(t *testing.T) {
	h := newJoinHarness(t)
	row := h.toReady()

	id := executioncontract.Identity{TenantID: testTenant, BusinessSessionID: testSession, RuntimeSessionID: testRuntimeID, Generation: testGeneration}
	wantReadiness := executioncontract.MediaReadinessID(id, "EG_1", testDest)
	if row.ReadinessID != wantReadiness || h.runtime.lastReady.ReadinessID != wantReadiness {
		t.Fatalf("readiness id = %q / %q, want %q", row.ReadinessID, h.runtime.lastReady.ReadinessID, wantReadiness)
	}
	if want := "lk:rt-1/lemonslice-avatar-agent/TR_v+TR_a"; row.SourceID != want || h.runtime.lastReady.SourceID != want {
		t.Fatalf("source id = %q, want %q", row.SourceID, want)
	}
	if e := h.runtime.lastReady; !e.MediaReady || !e.PlatformReady || e.DestinationID != testDest || e.EgressID != "EG_1" || e.ExpectedGeneration != testGeneration {
		t.Fatalf("runtime_ready evidence = %+v", e)
	}
	if h.egress.calls != 1 || h.runtime.readyCalls != 1 || h.ready.calls != 1 || h.platform.publishCalls != 0 {
		t.Fatalf("egress=%d ready=%d trigger=%d publish=%d", h.egress.calls, h.runtime.readyCalls, h.ready.calls, h.platform.publishCalls)
	}
	if h.sessions.memoryRepo.sessions[testSession].Status != domain.StatusReady {
		t.Fatal("READY trigger did not run")
	}
	// Room join, preview and READY alone never create media evidence.
	if row.MediaEvidenceID != "" || h.runtime.broadcastCalls != 0 {
		t.Fatal("media evidence created before first broadcast")
	}
	// Replay is a no-op.
	h.tick()
	if h.egress.calls != 1 || h.runtime.readyCalls != 1 {
		t.Fatal("replayed tick repeated side effects")
	}
}

func TestMediaJoinReadsOnlyTheSessionsOwnRoomAndTenant(t *testing.T) {
	h := newJoinHarness(t)
	// Another tenant's session has a room too, but this call names a tenant
	// with no runtime row: nothing is read and no egress starts.
	if err := h.join.ProcessSession(context.Background(), "tenant-2", testSession); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Fatalf("cross-tenant ProcessSession error = %v", err)
	}
	h.lk.participants["someone-elses-room"] = []*lkproto.ParticipantInfo{participant("lemonslice-avatar-agent", videoTrack("X"), audioTrack("Y"))}
	delete(h.lk.participants, testRuntimeID)
	h.tick()
	if h.egress.calls != 0 || h.repo.only(t).State == domain.MediaStateEgressStarting {
		t.Fatal("joined a room that is not this session's runtime room")
	}
}

func TestEvaluateAvatarSource(t *testing.T) {
	const avatar = "lemonslice-avatar-agent"
	cases := []struct {
		name         string
		participants []*lkproto.ParticipantInfo
		fallback     bool
		runtimeAudio string
		wantSource   string
		wantReason   string
	}{
		{"no avatar", []*lkproto.ParticipantInfo{participant("runtime-data")}, false, "", "", "avatar_missing"},
		{"unexpected identity", []*lkproto.ParticipantInfo{participant("some-agent", videoTrack("v"), audioTrack("a"))}, false, "", "", "avatar_missing"},
		{"video-only avatar, fallback off", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v"))}, false, "", "", "avatar_audio_missing"},
		{"avatar without video", []*lkproto.ParticipantInfo{participant(avatar, audioTrack("a"))}, false, "", "", "avatar_video_missing"},
		{"two avatar videos", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v1"), videoTrack("v2"), audioTrack("a"))}, false, "", "", "multiple_avatar_video"},
		{"extra studio mic", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v"), audioTrack("a")), participant("studio-mic", audioTrack("m"))}, false, "", "", "unexpected_media_publisher"},
		{"extra second avatar video", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v"), audioTrack("a")), participant("avatar-2", videoTrack("v2"))}, false, "", "", "unexpected_media_publisher"},
		{"healthy", []*lkproto.ParticipantInfo{participant("runtime-data"), participant(avatar, videoTrack("v"), audioTrack("a"))}, false, "", "lk:r/" + avatar + "/v+a", ""},
		{"egress recorder ignored", []*lkproto.ParticipantInfo{{Identity: "EG_x", Kind: lkproto.ParticipantInfo_EGRESS, Tracks: []*lkproto.TrackInfo{audioTrack("e")}}, participant(avatar, videoTrack("v"), audioTrack("a"))}, false, "", "lk:r/" + avatar + "/v+a", ""},
		{"muted extra track ignored", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v"), audioTrack("a")), participant("idle", &lkproto.TrackInfo{Sid: "m", Type: lkproto.TrackType_AUDIO, Muted: true})}, false, "", "lk:r/" + avatar + "/v+a", ""},
		{"fallback: one runtime audio", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v")), participant("runtime-audio", audioTrack("ra"))}, true, "runtime-audio", "lk:r/" + avatar + "/v+ra", ""},
		{"fallback: no runtime audio", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v"))}, true, "", "", "unexpected_media_publisher"},
		{"fallback: double audio", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v"), audioTrack("a")), participant("runtime-audio", audioTrack("ra"))}, true, "", "", "double_audio_source"},
		{"fallback: wrong runtime identity", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v")), participant("other", audioTrack("ra"))}, true, "runtime-audio", "", "unexpected_media_publisher"},
		{"fallback: runtime publishes video", []*lkproto.ParticipantInfo{participant(avatar, videoTrack("v")), participant("runtime-audio", audioTrack("ra"), videoTrack("rv"))}, true, "", "", "unexpected_media_publisher"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source, reason := EvaluateAvatarSource("r", tc.participants, avatar, tc.runtimeAudio, tc.fallback)
			if source != tc.wantSource || reason != tc.wantReason {
				t.Fatalf("got (%q,%q), want (%q,%q)", source, reason, tc.wantSource, tc.wantReason)
			}
		})
	}
}

func TestMediaJoinWrongSourceRecordsBlockerAndNoReadiness(t *testing.T) {
	h := newJoinHarness(t)
	h.lk.participants[testRuntimeID] = append(h.lk.participants[testRuntimeID], participant("studio-mic", audioTrack("m")))
	h.tick()
	row := h.repo.only(t)
	if row.State != domain.MediaStateAvatarWait || row.LastErrorClass != "unexpected_media_publisher" {
		t.Fatalf("state=%s blocker=%q", row.State, row.LastErrorClass)
	}
	if h.egress.calls != 0 || h.runtime.readyCalls != 0 || h.ready.calls != 0 {
		t.Fatal("proceeded past a wrong source")
	}
	h.clock.Advance(3 * time.Minute)
	h.tick()
	if got := h.repo.only(t).LastErrorClass; !strings.HasSuffix(got, "avatar_wait_timeout") {
		t.Fatalf("blocker after bound = %q", got)
	}
}

func TestMediaJoinVideoOnlyAvatarWithFallbackUsesOneRuntimeAudio(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) {
		h.cfg.AudioFallback = true
		h.lk.participants[testRuntimeID] = []*lkproto.ParticipantInfo{
			participant("lemonslice-avatar-agent", videoTrack("TR_v")), participant("runtime-audio", audioTrack("TR_ra")),
		}
	})
	row := h.toReady()
	if row.SourceID != "lk:rt-1/lemonslice-avatar-agent/TR_v+TR_ra" {
		t.Fatalf("source id = %q", row.SourceID)
	}
}

func TestMediaJoinLiveKitDeploymentMismatchStartsNoEgress(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) {
		info := h.repo.runtime[testTenant+"/"+testSession]
		info.LiveKitURL = "wss://other-deployment.example"
		h.repo.runtime[testTenant+"/"+testSession] = info
	})
	h.tick()
	row := h.repo.only(t)
	if row.LastErrorClass != "LIVEKIT_DEPLOYMENT_MISMATCH" || h.egress.calls != 0 {
		t.Fatalf("blocker=%q egress=%d", row.LastErrorClass, h.egress.calls)
	}
}

func TestLiveKitHostComparisonNormalizesSchemeAndPort(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"wss://lk.example.com", "lk.example.com", true},
		{"wss://LK.example.com:443/", "https://lk.example.com", true},
		{"wss://lk.example.com", "wss://lk.example.com:7880", false},
		{"", "", false},
		{"wss://a.example.com", "wss://b.example.com", false},
	} {
		if got := sameLiveKitHost(tc.a, tc.b); got != tc.same {
			t.Errorf("sameLiveKitHost(%q,%q) = %v", tc.a, tc.b, got)
		}
	}
}

func TestMediaJoinEgressFailureNeverActiveAndRetry(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.egress.err = errBoom })
	h.tick()
	if row := h.repo.only(t); row.State != domain.MediaStateEgressStarting || !strings.HasPrefix(row.LastErrorClass, "egress_start_failed") || h.runtime.readyCalls != 0 {
		t.Fatalf("state=%s blocker=%q", row.State, row.LastErrorClass)
	}
	// Started but never ACTIVE within the bound: no readiness.
	h.egress.err, h.egress.inactive = nil, true
	h.tick()
	h.clock.Advance(3 * time.Minute)
	h.tick()
	row := h.repo.only(t)
	if row.LastErrorClass != "egress_active_timeout" || h.runtime.readyCalls != 0 || h.ready.calls != 0 || h.egress.calls != 2 {
		t.Fatalf("blocker=%q ready=%d trigger=%d starts=%d", row.LastErrorClass, h.runtime.readyCalls, h.ready.calls, h.egress.calls)
	}
	// It becomes ACTIVE later: the same egress is used, not a second one.
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	h.tick()
	if h.repo.only(t).State != domain.MediaStateReady || h.egress.calls != 2 {
		t.Fatalf("state=%s starts=%d", h.repo.only(t).State, h.egress.calls)
	}
}

func TestMediaJoinFailedEgressIsReplacedNotReused(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.egress.inactive = true })
	h.tick()
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_FAILED, lkproto.StreamInfo_FAILED)
	h.egress.inactive = false
	h.tick() // observes failed, clears the id
	h.tick() // starts a fresh egress
	if h.egress.calls != 2 || h.repo.only(t).State != domain.MediaStateReady {
		t.Fatalf("starts=%d state=%s", h.egress.calls, h.repo.only(t).State)
	}
}

func TestMediaJoinIngestNeverHealthyBlocksReadyAndPublish(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.platform.health = domain.MediaLiveHealth{StreamHealth: "bad"} })
	h.tick()
	row := h.repo.only(t)
	if row.State != domain.MediaStateIngestCheck || row.LastErrorClass != "ingest_unhealthy" {
		t.Fatalf("state=%s blocker=%q", row.State, row.LastErrorClass)
	}
	if h.runtime.readyCalls != 0 || h.ready.calls != 0 || h.platform.publishCalls != 0 {
		t.Fatal("READY or publish reached with unhealthy ingest")
	}
	h.platform.health = domain.MediaLiveHealth{}
	h.tick()
	if h.repo.only(t).State != domain.MediaStateIngestCheck {
		t.Fatal("empty health accepted")
	}
}

func TestMediaJoinBindingMustBeThisSessionsUnpublishedLive(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.platform.binding.State = domain.MediaPlatformBindingPublished })
	h.tick()
	if row := h.repo.only(t); row.State != domain.MediaStatePending || row.LastErrorClass != "binding_not_bound" || h.egress.calls != 0 {
		t.Fatalf("state=%s blocker=%q egress=%d", row.State, row.LastErrorClass, h.egress.calls)
	}
}

func TestMediaJoinStaleGenerationEvidenceCannotMarkReady(t *testing.T) {
	h := newJoinHarness(t)
	h.runtime.view.Identity.Generation = "gen-0" // Runtime holds a different execution
	h.tick()
	row := h.repo.only(t)
	if row.State != domain.MediaStateReadinessSubmitted || row.LastErrorClass != "stale_generation" || h.ready.calls != 0 || h.runtime.readyCalls != 0 {
		t.Fatalf("state=%s blocker=%q trigger=%d", row.State, row.LastErrorClass, h.ready.calls)
	}
	// The runtime rejects a stale expected generation itself.
	h.runtime.view.Identity.Generation = testGeneration
	h.runtime.readyErr = &domain.MediaEvidenceError{Code: "stale_generation"}
	h.tick()
	if got := h.repo.only(t).LastErrorClass; got != "evidence_stale_generation" || h.ready.calls != 0 {
		t.Fatalf("blocker=%q trigger=%d", got, h.ready.calls)
	}
}

func TestMediaJoinSupersededGenerationRowIsCleanedAndCannotBeUsed(t *testing.T) {
	h := newJoinHarness(t)
	old := domain.MediaIdentity{TenantID: testTenant, StreamSessionID: testSession, RuntimeSessionID: "rt-old", Generation: "gen-old"}
	row, _, _ := h.repo.ClaimMediaSession(context.Background(), old, h.clock.Now(), time.Second)
	row.EgressID, row.State, row.BindingID = "EG_old", domain.MediaStateReady, "b-old"
	_ = h.repo.SaveMediaSession(context.Background(), row, true)
	h.lk.setEgress("EG_old", lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	h.tick()
	rows, _ := h.repo.ListMediaSessions(context.Background(), testTenant, testSession)
	states := map[string]domain.MediaState{}
	for _, r := range rows {
		states[r.Generation] = r.State
	}
	if states["gen-old"] != domain.MediaStateCleaned || states[testGeneration] != domain.MediaStateReady {
		t.Fatalf("states = %v", states)
	}
	if len(h.lk.stopCalls) != 1 || h.lk.stopCalls[0] != "EG_old" {
		t.Fatalf("stop calls = %v", h.lk.stopCalls)
	}
	if h.platform.endCalls != 0 {
		t.Fatalf("superseded cleanup ended the session's shared Live: ends=%d", h.platform.endCalls)
	}
}

func TestMediaJoinConcurrentWorkersProduceOneEgressAndOneEvidence(t *testing.T) {
	h := newJoinHarness(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
		}()
	}
	wg.Wait()
	h.tick()
	h.egress.mu.Lock()
	starts := h.egress.calls
	h.egress.mu.Unlock()
	h.runtime.mu.Lock()
	readies := h.runtime.readyCalls
	h.runtime.mu.Unlock()
	if starts != 1 || readies != 1 || h.ready.calls != 1 {
		t.Fatalf("starts=%d readyEvidence=%d trigger=%d, want one each", starts, readies, h.ready.calls)
	}
}

func TestMediaJoinRestartResumesFromRowWithoutSecondEgress(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.egress.inactive = true })
	h.tick() // egress started, not yet ACTIVE
	if h.egress.calls != 1 {
		t.Fatalf("starts = %d", h.egress.calls)
	}
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	h.rebuild() // new process, same durable row
	h.tick()
	if h.repo.only(t).State != domain.MediaStateReady || h.egress.calls != 1 || h.runtime.readyCalls != 1 {
		t.Fatalf("state=%s starts=%d ready=%d", h.repo.only(t).State, h.egress.calls, h.runtime.readyCalls)
	}
}

func TestMediaJoinReadinessAlreadyAppliedIsNotResubmitted(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.ready.err = errBoom })
	h.tick()
	if row := h.repo.only(t); row.State != domain.MediaStateReadinessSubmitted || row.LastErrorClass != "ready_trigger_failed" {
		t.Fatalf("state=%s blocker=%q", row.State, row.LastErrorClass)
	}
	h.ready.err = nil
	h.tick()
	if h.repo.only(t).State != domain.MediaStateReady || h.runtime.readyCalls != 1 {
		t.Fatalf("state=%s readyEvidence=%d, want one submit across the retry", h.repo.only(t).State, h.runtime.readyCalls)
	}
}

func TestMediaJoinReadinessConflictIsABlocker(t *testing.T) {
	h := newJoinHarness(t)
	h.runtime.view.RuntimeReady, h.runtime.view.ReadinessID = true, "mr:someone-else"
	h.tick()
	if row := h.repo.only(t); row.LastErrorClass != "readiness_conflict" || h.ready.calls != 0 {
		t.Fatalf("blocker=%q trigger=%d", row.LastErrorClass, h.ready.calls)
	}
}

// ---- GoLive ----

func TestGoLiveRecheckRefusesAndLeavesLiveUnpublished(t *testing.T) {
	for name, breakIt := range map[string]func(*joinHarness){
		"avatar left": func(h *joinHarness) {
			h.lk.participants[testRuntimeID] = []*lkproto.ParticipantInfo{participant("runtime-data")}
		},
		"egress stopped": func(h *joinHarness) {
			h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_COMPLETE, lkproto.StreamInfo_FINISHED)
		},
		"ingest bad":      func(h *joinHarness) { h.platform.health = domain.MediaLiveHealth{StreamHealth: "bad"} },
		"binding changed": func(h *joinHarness) { h.platform.binding.DestinationID = "dest-other" },
		"publisher changed": func(h *joinHarness) {
			h.lk.participants[testRuntimeID] = []*lkproto.ParticipantInfo{participant("other-avatar", videoTrack("TR_v2"), audioTrack("TR_a"))}
		},
		"deployment moved": func(h *joinHarness) {
			info := h.repo.runtime[testTenant+"/"+testSession]
			info.LiveKitURL = "wss://elsewhere.example"
			h.repo.runtime[testTenant+"/"+testSession] = info
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newJoinHarness(t)
			h.toReady()
			mergeMediaReadiness(h)
			breakIt(h)
			err := h.join.PrepareGoLive(context.Background(), testTenant, testSession)
			if !errors.Is(err, domain.ErrMediaRecheckFailed) {
				t.Fatalf("PrepareGoLive error = %v", err)
			}
			if h.platform.publishCalls != 0 {
				t.Fatal("Live was published despite a failed re-check")
			}
		})
	}
}

// mergeMediaReadiness mirrors ai-connector's D6 metadata merge after the
// Runtime applied runtime_ready.
func mergeMediaReadiness(h *joinHarness) {
	key := testTenant + "/" + testSession
	info := h.repo.runtime[key]
	info.Metadata[executioncontract.MediaReadinessKey] = map[string]any{
		"generation": testGeneration, "runtime_session_id": testRuntimeID, "readiness_id": h.repo.only(h.t).ReadinessID,
	}
	h.repo.runtime[key] = info
}

func TestGoLivePublishesOnceAndConfirmsLive(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	row := h.repo.only(t)
	if row.State != domain.MediaStatePublished || row.LiveConfirmedAt == nil || row.PublishRequestedAt == nil || h.platform.publishCalls != 1 {
		t.Fatalf("state=%s confirmed=%v publishes=%d", row.State, row.LiveConfirmedAt, h.platform.publishCalls)
	}
	// A replayed GoLive after a crash does not publish again.
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil || h.platform.publishCalls != 1 {
		t.Fatalf("replay err=%v publishes=%d", err, h.platform.publishCalls)
	}
}

func TestGoLiveWithoutMediaReadinessRecordIsRefused(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady() // D6 not merged
	err := h.join.PrepareGoLive(context.Background(), testTenant, testSession)
	if !errors.Is(err, domain.ErrMediaReadinessRequired) || h.platform.publishCalls != 0 {
		t.Fatalf("err=%v publishes=%d", err, h.platform.publishCalls)
	}
}

func TestGoLivePublishFailureKeepsReadyAndAllowsRetry(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	h.platform.publishErr = errBoom
	err := h.join.PrepareGoLive(context.Background(), testTenant, testSession)
	if !errors.Is(err, domain.ErrMediaPublishFailed) {
		t.Fatalf("err = %v", err)
	}
	if row := h.repo.only(t); row.State != domain.MediaStateReady || row.LiveConfirmedAt != nil {
		t.Fatalf("state=%s confirmed=%v", row.State, row.LiveConfirmedAt)
	}
	h.platform.publishErr = nil
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestGoLivePublishNotConfirmedLiveEndsTheLive(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	h.platform.publishState = domain.MediaPlatformBindingBound
	err := h.join.PrepareGoLive(context.Background(), testTenant, testSession)
	if !errors.Is(err, domain.ErrMediaPublishFailed) || h.platform.endCalls != 1 {
		t.Fatalf("err=%v ends=%d", err, h.platform.endCalls)
	}
}

func TestFaultCleanupStopsEgressThenEndsLiveAndRecordsRefs(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	h.join.FaultCleanup(context.Background(), testTenant, testSession, "golive_transition_failed")
	row := h.repo.only(t)
	if row.State != domain.MediaStateCleaned || row.Cleanup.Status != domain.MediaCleanupDone ||
		row.Cleanup.Refs["egress"] != "stopped" || row.Cleanup.Refs["platform_live"] != "ended" {
		t.Fatalf("state=%s cleanup=%+v", row.State, row.Cleanup)
	}
	if len(h.lk.stopCalls) != 1 || h.platform.endCalls != 1 {
		t.Fatalf("stops=%v ends=%d", h.lk.stopCalls, h.platform.endCalls)
	}
	// After a fault cleanup a new GoLive cannot publish again.
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); !errors.Is(err, domain.ErrMediaReadinessRequired) || h.platform.publishCalls != 1 {
		t.Fatalf("second GoLive err=%v publishes=%d", err, h.platform.publishCalls)
	}
}

// ---- first broadcast and live monitoring ----

func liveHarness(t *testing.T) *joinHarness {
	t.Helper()
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	h.setStatus(domain.StatusLive)
	return h
}

func playback(h *joinHarness, at time.Time) {
	h.runtime.view.OpeningTurnID = "turn-1"
	h.runtime.view.Opening = &domain.MediaOpening{OpeningTurnID: "turn-1", MediaUtteranceID: "utt-1", ApprovedEnvelopeHash: "hash", PlaybackStartedAt: &at}
}

func TestFirstBroadcastCorrelatesOpeningWithLiveAndEgress(t *testing.T) {
	h := liveHarness(t)
	h.clock.Advance(5 * time.Second)
	started := h.clock.Now().Add(-2 * time.Second) // before live_confirmed_at? no: after
	started = h.repo.only(t).LiveConfirmedAt.Add(3 * time.Second)
	playback(h, started)
	h.tick()
	row := h.repo.only(t)
	id := executioncontract.Identity{TenantID: testTenant, BusinessSessionID: testSession, RuntimeSessionID: testRuntimeID, Generation: testGeneration}
	want := executioncontract.MediaEvidenceID(id, "EG_1", "turn-1", "utt-1")
	if row.MediaEvidenceID != want || row.State != domain.MediaStateBroadcastEvidenced {
		t.Fatalf("evidence=%q state=%s", row.MediaEvidenceID, row.State)
	}
	if row.FirstBroadcastAt == nil || !row.FirstBroadcastAt.Equal(started) {
		t.Fatalf("first_broadcast_at = %v, want max(playback, live_confirmed) = %v", row.FirstBroadcastAt, started)
	}
	if h.runtime.lastBroadcast.MediaEvidenceID != want || h.runtime.broadcastCalls != 1 {
		t.Fatalf("runtime evidence = %+v calls=%d", h.runtime.lastBroadcast, h.runtime.broadcastCalls)
	}
	// Replay: same id, no second Runtime write.
	h.tick()
	if h.runtime.broadcastCalls != 1 || h.repo.only(t).MediaEvidenceID != want {
		t.Fatal("replay changed evidence")
	}
}

func TestFirstBroadcastAtIsLiveConfirmationWhenPlaybackStartedEarlier(t *testing.T) {
	h := liveHarness(t)
	confirmed := *h.repo.only(t).LiveConfirmedAt
	playback(h, confirmed.Add(-time.Minute))
	h.tick()
	if got := h.repo.only(t).FirstBroadcastAt; got == nil || !got.Equal(confirmed) {
		t.Fatalf("first_broadcast_at = %v, want live_confirmed_at %v", got, confirmed)
	}
}

func TestFirstBroadcastRequiresCorrelation(t *testing.T) {
	now := time.Date(2026, 9, 30, 10, 5, 0, 0, time.UTC)
	for name, mutate := range map[string]func(*joinHarness){
		"receipt missing":       func(h *joinHarness) { h.runtime.view.Opening = nil },
		"playback missing":      func(h *joinHarness) { playback(h, now); h.runtime.view.Opening.PlaybackStartedAt = nil },
		"readiness mismatch":    func(h *joinHarness) { playback(h, now); h.runtime.view.ReadinessID = "mr:other" },
		"wrong opening turn":    func(h *joinHarness) { playback(h, now); h.runtime.view.OpeningTurnID = "turn-2" },
		"utterance missing":     func(h *joinHarness) { playback(h, now); h.runtime.view.Opening.MediaUtteranceID = "" },
		"stale generation view": func(h *joinHarness) { playback(h, now); h.runtime.view.Identity.Generation = "gen-0" },
		"egress not active": func(h *joinHarness) {
			playback(h, now)
			h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_FAILED, lkproto.StreamInfo_FAILED)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := liveHarness(t)
			mutate(h)
			h.tick()
			if row := h.repo.only(t); row.MediaEvidenceID != "" || h.runtime.broadcastCalls != 0 {
				t.Fatalf("evidence=%q runtimeCalls=%d", row.MediaEvidenceID, h.runtime.broadcastCalls)
			}
		})
	}
}

func TestFirstBroadcastRuntimeRejectionStoresNoEvidence(t *testing.T) {
	h := liveHarness(t)
	playback(h, h.repo.only(t).LiveConfirmedAt.Add(time.Second))
	h.runtime.broadcastErr = &domain.MediaEvidenceError{Code: "uncorrelated_media"}
	h.tick()
	row := h.repo.only(t)
	if row.MediaEvidenceID != "" || row.LastErrorClass != "evidence_uncorrelated_media" {
		t.Fatalf("evidence=%q blocker=%q", row.MediaEvidenceID, row.LastErrorClass)
	}
}

func TestFirstBroadcastLostResponseReplayStoresSameIdentity(t *testing.T) {
	h := liveHarness(t)
	playback(h, h.repo.only(t).LiveConfirmedAt.Add(time.Second))
	id := executioncontract.MediaEvidenceID(executioncontract.Identity{TenantID: testTenant, BusinessSessionID: testSession, RuntimeSessionID: testRuntimeID, Generation: testGeneration}, "EG_1", "turn-1", "utt-1")
	// The Runtime applied it, but our persist step was lost.
	h.runtime.view.FirstBroadcast, h.runtime.view.FirstPlayableEvidenceID = true, id
	h.tick()
	if got := h.repo.only(t).MediaEvidenceID; got != id {
		t.Fatalf("evidence = %q, want %q", got, id)
	}
	// A different accepted evidence id is a conflict, never adopted.
	h2 := liveHarness(t)
	playback(h2, h2.repo.only(t).LiveConfirmedAt.Add(time.Second))
	h2.runtime.view.FirstBroadcast, h2.runtime.view.FirstPlayableEvidenceID = true, "me:someone-else"
	h2.tick()
	if h2.repo.only(t).MediaEvidenceID != "" {
		t.Fatal("adopted a foreign evidence id")
	}
}

func TestOpeningNeverPlaysCreatesNoEvidenceAndDoesNotFailTheSession(t *testing.T) {
	h := liveHarness(t)
	h.clock.Advance(5 * time.Minute)
	h.tick()
	row := h.repo.only(t)
	if row.MediaEvidenceID != "" || row.LastErrorClass != "opening_playback_missing" {
		t.Fatalf("evidence=%q blocker=%q", row.MediaEvidenceID, row.LastErrorClass)
	}
	if h.sessions.memoryRepo.sessions[testSession].Status != domain.StatusLive {
		t.Fatal("010 changed the business status")
	}
}

func TestMidLiveLossOpensAndClosesIntervalsWithoutRuntimeHealth(t *testing.T) {
	h := liveHarness(t)
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_FAILED, lkproto.StreamInfo_FAILED)
	h.platform.health = domain.MediaLiveHealth{StreamHealth: "bad"}
	h.tick()
	h.tick() // idempotent: still one open interval per source
	intervals, _ := h.repo.ListMediaIntervals(context.Background(), domain.MediaIdentity{})
	if len(intervals) != 2 {
		t.Fatalf("intervals = %+v, want one media and one platform", intervals)
	}
	sources := map[string]bool{}
	for _, i := range intervals {
		sources[i.Source] = true
		if i.EndedAt != nil {
			t.Fatalf("interval closed early: %+v", i)
		}
	}
	if !sources["media"] || !sources["platform"] {
		t.Fatalf("sources = %v", sources)
	}
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	h.platform.health = domain.MediaLiveHealth{StreamHealth: "good"}
	h.clock.Advance(10 * time.Second)
	h.tick()
	intervals, _ = h.repo.ListMediaIntervals(context.Background(), domain.MediaIdentity{})
	for _, i := range intervals {
		if i.EndedAt == nil {
			t.Fatalf("interval not closed on recovery: %+v", i)
		}
	}
	// The API never writes health evidence to the Runtime (FLAG-010-1): the
	// Runtime double exposes only runtime_ready and first_ai_broadcast.
}

func TestMidLiveAvatarLeftOpensMediaInterval(t *testing.T) {
	h := liveHarness(t)
	h.lk.participants[testRuntimeID] = []*lkproto.ParticipantInfo{participant("runtime-data")}
	h.tick()
	intervals, _ := h.repo.ListMediaIntervals(context.Background(), domain.MediaIdentity{})
	if len(intervals) != 1 || intervals[0].Source != "media" || intervals[0].Reason != "avatar_avatar_missing" {
		t.Fatalf("intervals = %+v", intervals)
	}
}

func TestUnknownProbeChangesNoInterval(t *testing.T) {
	h := liveHarness(t)
	h.lk.listErr = errBoom
	h.platform.healthErr = errBoom
	h.tick()
	if intervals, _ := h.repo.ListMediaIntervals(context.Background(), domain.MediaIdentity{}); len(intervals) != 0 {
		t.Fatalf("transport failure produced intervals: %+v", intervals)
	}
}

// ---- cleanup ----

func TestCleanupOnEndStopsEgressThenEndsPublishedLiveOnceAndLeavesOutcome(t *testing.T) {
	h := liveHarness(t)
	h.setStatus(domain.StatusEnding)
	h.tick()
	row := h.repo.only(t)
	if row.State != domain.MediaStateCleaned || row.Cleanup.Refs["egress"] != "stopped" || row.Cleanup.Refs["platform_live"] != "ended" ||
		row.Cleanup.Refs["media"] == "" || row.Cleanup.Refs["livekit_room"] == "" {
		t.Fatalf("cleanup = %+v state=%s", row.Cleanup, row.State)
	}
	h.tick() // replay
	h.setStatus(domain.StatusEnded)
	h.tick()
	if len(h.lk.stopCalls) != 1 || h.platform.endCalls != 1 {
		t.Fatalf("stops=%v ends=%d, want exactly one each", h.lk.stopCalls, h.platform.endCalls)
	}
	if h.sessions.memoryRepo.sessions[testSession].Status != domain.StatusEnded {
		t.Fatal("business outcome changed")
	}
}

func TestCleanupEndsAnUnpublishedLive(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	h.setStatus(domain.StatusCanceled)
	h.tick()
	row := h.repo.only(t)
	if row.Cleanup.Refs["platform_live"] != "ended" || h.platform.endCalls != 1 || row.State != domain.MediaStateCleaned {
		t.Fatalf("cleanup=%+v ends=%d", row.Cleanup, h.platform.endCalls)
	}
}

// Ending a never-published Live is best effort: a Facebook failure must not block the cleanup.
func TestCleanupUnpublishedLiveEndFailureDoesNotBlock(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	h.platform.endErr = errBoom
	h.setStatus(domain.StatusCanceled)
	h.tick()
	row := h.repo.only(t)
	if row.Cleanup.Refs["platform_live"] != "not_published" || row.State != domain.MediaStateCleaned {
		t.Fatalf("cleanup=%+v state=%s", row.Cleanup, row.State)
	}
}

// With NO publish ever requested nothing can be broadcasting, so the cleanup is bounded and ends failed.
func TestCleanupRetriesBoundedThenFailsWithoutRewritingOutcome(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	h.lk.stopErr = errBoom
	h.platform.endErr = errBoom // best-effort end of the unpublished Live fails: still "not_published"
	h.setStatus(domain.StatusFailed)
	for i := 0; i < 2; i++ {
		_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
		if row := h.repo.only(t); row.State != domain.MediaStateCleaning || row.Cleanup.Refs["platform_live"] != "not_published" {
			t.Fatalf("attempt %d: state=%s cleanup=%+v", i+1, row.State, row.Cleanup)
		}
	}
	_ = h.join.ProcessSession(context.Background(), testTenant, testSession) // attempt 3 = MaxCleanupAttempts
	row := h.repo.only(t)
	if row.State != domain.MediaStateFailed || row.Cleanup.Status != domain.MediaCleanupFailed {
		t.Fatalf("state=%s cleanup=%+v", row.State, row.Cleanup)
	}
	if h.sessions.memoryRepo.sessions[testSession].Status != domain.StatusFailed {
		t.Fatal("business outcome changed")
	}
}

// With a publish requested a Live may be broadcasting: the cleanup never turns failed, it backs off.
func TestCleanupOfAPublishedLiveNeverGivesUpAndBacksOff(t *testing.T) {
	h := liveHarness(t)
	h.platform.endErr = errBoom
	h.lk.stopErr = nil
	h.setStatus(domain.StatusFailed)
	for i := 0; i < h.cfg.MaxCleanupAttempts+3; i++ {
		_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
		h.clock.Advance(6 * time.Minute)
		if row := h.repo.only(t); row.State != domain.MediaStateCleaning || row.Cleanup.Refs["egress"] != "stopped" {
			t.Fatalf("attempt %d: state=%s cleanup=%+v", i+1, row.State, row.Cleanup)
		}
	}
	if len(h.lk.stopCalls) != 1 {
		t.Fatalf("egress stopped %d times; a done step must not repeat", len(h.lk.stopCalls))
	}
	if h.sessions.memoryRepo.sessions[testSession].Status != domain.StatusFailed {
		t.Fatal("business outcome changed")
	}
}

func TestCleanupTreatsAlreadyEndedEgressAsDone(t *testing.T) {
	h := liveHarness(t)
	h.lk.stopErr = twirp.NewError(twirp.NotFound, "egress not found")
	h.setStatus(domain.StatusEnding)
	h.tick()
	if row := h.repo.only(t); row.State != domain.MediaStateCleaned || row.Cleanup.Refs["egress"] != "stopped" {
		t.Fatalf("state=%s cleanup=%+v", row.State, row.Cleanup)
	}
}

func TestMediaGateAppliesOnlyWhenEnabledAndFacebookP0(t *testing.T) {
	h := newJoinHarness(t)
	if ok, _ := h.join.Applies(context.Background(), testTenant, testSession); !ok {
		t.Fatal("gate does not apply to a Facebook P0 session")
	}
	if ok, _ := h.join.Applies(context.Background(), testTenant, "other"); ok {
		t.Fatal("gate applies to a non-P0 session")
	}
	h.cfg.Enabled = false
	h.rebuild()
	if ok, _ := h.join.Applies(context.Background(), testTenant, testSession); ok {
		t.Fatal("disabled gate applies")
	}
	h.join.Tick(context.Background()) // disabled: no work, no panic
}

func TestNoSecretsInRowsOrLogsSurface(t *testing.T) {
	h := liveHarness(t)
	row := h.repo.only(t)
	for _, value := range []string{row.SourceID, row.RoomName, row.ExternalLiveID, row.LastErrorClass, row.EgressID, row.ReadinessID} {
		if strings.Contains(value, "rtmp") || strings.Contains(strings.ToLower(value), "key=") {
			t.Fatalf("row value looks like a stream URL/key: %q", value)
		}
	}
}

// F3: an observation gap is visible. last_ok advances only on a positive observation; a failure
// or an unknown probe never moves it, so 018 can treat time past it as unknown, not healthy.
func TestLastObservedOKAdvancesOnlyOnPositiveObservation(t *testing.T) {
	h := liveHarness(t)
	id := h.repo.only(t).MediaIdentity
	lastOK := func(source string) time.Time {
		h.repo.mu.Lock()
		defer h.repo.mu.Unlock()
		return h.repo.lastOK[rowKey(id)+"/"+source]
	}
	h.tick() // healthy
	first := h.clock.Now()
	if !lastOK("media").Equal(first) || !lastOK("platform").Equal(first) {
		t.Fatalf("after healthy tick: media=%v platform=%v want %v", lastOK("media"), lastOK("platform"), first)
	}
	h.clock.Advance(10 * time.Second)
	h.lk.listErr = errBoom // unknown probes
	h.platform.healthErr = errBoom
	h.tick()
	if !lastOK("media").Equal(first) || !lastOK("platform").Equal(first) {
		t.Fatalf("unknown probe moved last_ok: media=%v platform=%v", lastOK("media"), lastOK("platform"))
	}
	h.lk.listErr = nil
	h.platform.healthErr = nil
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_FAILED, lkproto.StreamInfo_FAILED)
	h.platform.health = domain.MediaLiveHealth{StreamHealth: "bad"}
	h.clock.Advance(10 * time.Second)
	h.tick()
	if !lastOK("media").Equal(first) || !lastOK("platform").Equal(first) {
		t.Fatalf("failed observation moved last_ok: media=%v platform=%v", lastOK("media"), lastOK("platform"))
	}
}

func TestMediaJoinEndedEgressDuringIngestCheckRestartsFromAvatarWait(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.platform.health = domain.MediaLiveHealth{StreamHealth: "bad"} })
	h.tick()
	if h.repo.only(t).State != domain.MediaStateIngestCheck {
		t.Fatalf("state=%s", h.repo.only(t).State)
	}
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_COMPLETE, lkproto.StreamInfo_FINISHED)
	h.tick() // too soon: a dying stream must not be replaced every tick
	if h.egress.calls != 1 {
		t.Fatalf("egress restarted without the dwell: starts=%d", h.egress.calls)
	}
	h.clock.Advance(31 * time.Second)
	h.tick() // observes the ended egress, goes back and starts a fresh one in the same tick
	if h.egress.calls != 2 {
		t.Fatalf("egress starts=%d, want a fresh egress after the ended one", h.egress.calls)
	}
}

func TestMediaBlockerNamesAnIngestFacebookCannotSee(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.platform.health = domain.MediaLiveHealth{} })
	h.tick()
	if got := h.join.MediaBlocker(context.Background(), testTenant, testSession); got != "" {
		t.Fatalf("blocker %q right after ingest_check began", got)
	}
	h.clock.Advance(61 * time.Second)
	h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	h.tick()
	if got := h.join.MediaBlocker(context.Background(), testTenant, testSession); got != "facebook_ingest_not_received" {
		t.Fatalf("blocker %q, want facebook_ingest_not_received", got)
	}
}

// Facebook no longer reports stream_health, so ingest is proven by progress between polls; a READY session
// that is not polled would reach go-live with an expired baseline. READY therefore keeps reading health.
func TestReadySessionKeepsReadingIngestHealthBeforePublish(t *testing.T) {
	h := newJoinHarness(t, func(h *joinHarness) { h.cfg.WarmIngestEvidence = true })
	h.toReady()
	h.platform.mu.Lock()
	before := h.platform.healthCalls
	h.platform.mu.Unlock()
	h.tick() // the read runs in the background, outside the row claim
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.platform.mu.Lock()
		got := h.platform.healthCalls - before
		h.platform.mu.Unlock()
		if got >= 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("READY made no background health read")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
