package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/twitchtv/twirp"
)

// MEDIUM-1: readiness metadata outlives recovery and fault cleanup; the view needs a live media row.
func TestMediaLiveIsFalseOnceTheRowIsCleaned(t *testing.T) {
	live := func(h *joinHarness) bool {
		return h.join.MediaLive(context.Background(), testTenant, testSession, testGeneration)
	}
	t.Run("normal path stays true", func(t *testing.T) {
		h := liveHarness(t)
		if !live(h) {
			t.Fatal("published row is not live")
		}
	})
	t.Run("recovery or end cleaned", func(t *testing.T) {
		h := liveHarness(t)
		h.setStatus(domain.StatusEnding)
		h.tick()
		if h.repo.only(t).State != domain.MediaStateCleaned || live(h) {
			t.Fatal("cleaned row still reads as live")
		}
	})
	t.Run("fault cleaned", func(t *testing.T) {
		h := liveHarness(t)
		h.join.FaultCleanup(context.Background(), testTenant, testSession, "golive_transition_failed")
		if live(h) {
			t.Fatal("fault-cleaned row still reads as live")
		}
	})
	t.Run("other generation", func(t *testing.T) {
		h := liveHarness(t)
		if h.join.MediaLive(context.Background(), testTenant, testSession, "gen-other") {
			t.Fatal("another generation reads as live")
		}
	})
}

// LOW-5: only the provider's twirp code proves the egress is gone or complete; text proves nothing.
func TestBenignEgressStopUsesTwirpCodesNotText(t *testing.T) {
	for _, err := range []error{
		errors.New("404 page not found"), errors.New("extended"), errors.New("intended"), errors.New("already"),
		errors.New("egress_complete"), twirp.NewError(twirp.Unavailable, "not found already ended"), twirp.NewError(twirp.Internal, "ended"),
	} {
		if benignEgressStop(err) {
			t.Errorf("%v treated as a stopped egress", err)
		}
	}
	for _, code := range []twirp.ErrorCode{twirp.NotFound, twirp.FailedPrecondition} {
		if !benignEgressStop(twirp.NewError(code, "x")) {
			t.Errorf("%s not benign", code)
		}
	}
}

// LOW-1: a session ended between the caller's read and the publish does not publish.
func TestPrepareGoLiveDoesNotPublishForASessionEndedMeanwhile(t *testing.T) {
	h := newJoinHarness(t)
	h.toReady()
	mergeMediaReadiness(h)
	h.setStatus(domain.StatusEnding)
	err := h.join.PrepareGoLive(context.Background(), testTenant, testSession)
	if err == nil || h.platform.publishCalls != 0 || h.repo.only(t).PublishRequestedAt != nil {
		t.Fatalf("err=%v publishCalls=%d", err, h.platform.publishCalls)
	}
}
