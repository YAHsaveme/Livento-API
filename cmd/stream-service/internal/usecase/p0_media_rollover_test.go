package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func rolledAvatar(video, audio string) []*lkproto.ParticipantInfo {
	return []*lkproto.ParticipantInfo{participant("runtime-data"),
		participant("lemonslice-avatar-agent", videoTrack(video), audioTrack(audio))}
}

func TestMediaPreparationUsesTracksAfterRollover(t *testing.T) {
	h := newJoinHarness(t)
	h.lk.participantHook = func(call int) []*lkproto.ParticipantInfo {
		if call == 1 {
			return rolledAvatar("TR_v", "TR_a")
		}
		return rolledAvatar("TR_v2", "TR_a2")
	}
	row := h.toReady()
	if row.SourceID != "lk:rt-1/lemonslice-avatar-agent/TR_v2+TR_a2" || h.runtime.lastReady.SourceID != row.SourceID {
		t.Fatalf("stale readiness: row=%s runtime=%s", row.SourceID, h.runtime.lastReady.SourceID)
	}
}

func TestGoLiveRenewsSourceAfterAvatarRollover(t *testing.T) {
	h := newJoinHarness(t)
	before := h.toReady()
	mergeMediaReadiness(h)
	h.lk.participants[testRuntimeID] = rolledAvatar("TR_v2", "TR_a2")
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	row := h.repo.only(t)
	if row.SourceID != "lk:rt-1/lemonslice-avatar-agent/TR_v2+TR_a2" || h.runtime.lastReady.SourceID != row.SourceID ||
		row.ReadinessID != before.ReadinessID || row.EgressID != before.EgressID || row.DestinationID != before.DestinationID ||
		!row.ReadinessRecordedAt.Equal(*before.ReadinessRecordedAt) || h.egress.calls != 1 || h.platform.publishCalls != 1 || h.runtime.readyCalls != 2 {
		t.Fatalf("renewal row=%+v ready=%+v egress=%d publish=%d readyCalls=%d", row, h.runtime.lastReady, h.egress.calls, h.platform.publishCalls, h.runtime.readyCalls)
	}
}

func TestGoLiveRolloverStillRequiresHealthyMediaAndBinding(t *testing.T) {
	for name, breakIt := range map[string]func(*joinHarness){
		"egress stopped": func(h *joinHarness) {
			h.lk.setEgress("EG_1", lkproto.EgressStatus_EGRESS_COMPLETE, lkproto.StreamInfo_FINISHED)
		},
		"ingest unhealthy":       func(h *joinHarness) { h.platform.health.StreamHealth = "bad" },
		"binding replaced":       func(h *joinHarness) { h.platform.binding.BindingID = "other" },
		"external live replaced": func(h *joinHarness) { h.platform.binding.ExternalSessionID = "other" },
		"destination changed":    func(h *joinHarness) { h.platform.binding.DestinationID = "other" },
		"extra publisher": func(h *joinHarness) {
			h.lk.participants[testRuntimeID] = append(h.lk.participants[testRuntimeID], participant("intruder", videoTrack("TR_extra")))
		},
		"avatar absent":   func(h *joinHarness) { h.lk.participants[testRuntimeID] = nil },
		"already started": func(h *joinHarness) { h.runtime.startCommandID = "start" },
		"publish intent": func(h *joinHarness) {
			at := h.clock.Now()
			h.repo.rows[rowKey(h.repo.only(t).MediaIdentity)].PublishRequestedAt = &at
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newJoinHarness(t)
			before := h.toReady()
			mergeMediaReadiness(h)
			h.lk.participants[testRuntimeID] = rolledAvatar("TR_v2", "TR_a2")
			breakIt(h)
			if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); !errors.Is(err, domain.ErrMediaRecheckFailed) {
				t.Fatalf("failed recheck: %v", err)
			}
			if row := h.repo.only(t); row.SourceID != before.SourceID || h.platform.publishCalls != 0 || h.runtime.readyCalls != 1 {
				t.Fatalf("failed recheck mutated readiness: row=%+v publishes=%d readyCalls=%d", row, h.platform.publishCalls, h.runtime.readyCalls)
			}
		})
	}
}

func TestGoLiveSourceRenewalRetryAfterLostAcknowledgement(t *testing.T) {
	h := newJoinHarness(t)
	before := h.toReady()
	mergeMediaReadiness(h)
	h.lk.participants[testRuntimeID] = rolledAvatar("TR_v2", "TR_a2")
	h.runtime.afterReady = func() error { return errBoom } // Runtime applied, D6/reply lost.
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); !errors.Is(err, domain.ErrMediaRecheckFailed) {
		t.Fatalf("lost reply: %v", err)
	}
	if h.repo.only(t).SourceID != before.SourceID || h.platform.publishCalls != 0 || h.runtime.readyCalls != 2 {
		t.Fatal("source was checkpointed without the acknowledgement")
	}
	h.runtime.afterReady = nil
	h.rebuild()
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil || h.runtime.readyCalls != 2 || h.platform.publishCalls != 1 {
		t.Fatalf("retry: %v readyCalls=%d publishes=%d", err, h.runtime.readyCalls, h.platform.publishCalls)
	}
}

func TestGoLiveSourceRenewalRetryAfterCheckpointFailure(t *testing.T) {
	h := newJoinHarness(t)
	before := h.toReady()
	mergeMediaReadiness(h)
	h.lk.participants[testRuntimeID] = rolledAvatar("TR_v2", "TR_a2")
	h.repo.saveHook = func(row *domain.P0MediaSession) error {
		if row.SourceID != before.SourceID {
			return errBoom
		}
		return nil
	}
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); !errors.Is(err, domain.ErrMediaRecheckFailed) || h.platform.publishCalls != 0 {
		t.Fatalf("checkpoint failure: %v publishes=%d", err, h.platform.publishCalls)
	}
	h.repo.saveHook = nil
	h.clock.Advance(time.Minute) // the failed save could not release the lease
	h.rebuild()
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil || h.runtime.readyCalls != 2 || h.platform.publishCalls != 1 {
		t.Fatalf("retry: %v readyCalls=%d publishes=%d", err, h.runtime.readyCalls, h.platform.publishCalls)
	}
}

func TestGoLiveReconcilesAcceptedRenewalWhenOriginalSourceReturns(t *testing.T) {
	h := newJoinHarness(t)
	before := h.toReady()
	mergeMediaReadiness(h)
	h.lk.participants[testRuntimeID] = rolledAvatar("TR_v2", "TR_a2")
	h.runtime.afterReady = func() error { return errBoom }
	_ = h.join.PrepareGoLive(context.Background(), testTenant, testSession)
	if h.repo.only(t).SourceID != before.SourceID || h.runtime.readyMedia.SourceID == before.SourceID {
		t.Fatal("fixture did not model an accepted renewal with lost acknowledgement")
	}
	h.runtime.afterReady = nil
	h.lk.participants[testRuntimeID] = rolledAvatar("TR_v", "TR_a")
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil ||
		h.runtime.readyMedia.SourceID != before.SourceID || h.platform.publishCalls != 1 {
		t.Fatalf("original source retry: %v runtime=%+v publishes=%d", err, h.runtime.readyMedia, h.platform.publishCalls)
	}
}

func TestGoLiveRefusesIfSourceRollsAgainWhileRecordingReadiness(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	h.lk.participants[testRuntimeID] = rolledAvatar("TR_v2", "TR_a2")
	h.runtime.afterReady = func() error {
		h.lk.participants[testRuntimeID] = rolledAvatar("TR_v3", "TR_a3")
		return nil
	}
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); !errors.Is(err, domain.ErrMediaRecheckFailed) || h.platform.publishCalls != 0 {
		t.Fatalf("second rollover: %v publishes=%d", err, h.platform.publishCalls)
	}
	h.runtime.afterReady = nil
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil || h.platform.publishCalls != 1 {
		t.Fatalf("retry: %v publishes=%d", err, h.platform.publishCalls)
	}
}
