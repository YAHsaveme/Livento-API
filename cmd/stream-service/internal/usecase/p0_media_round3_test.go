package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P1-B (round 3): the production path. One STORED terminal binding read ten times over ten minutes is ONE
// observation time (the binding's own change time); the monitor never restamps it, and a failing read keeps it.
func TestOneStoredTerminalBindingReadTenTimesIsOneObservationTime(t *testing.T) {
	h := liveHarness(t)
	h.cfg.LiveGoneDetection = true
	h.rebuild()
	changedAt := h.clock.Now().Add(-5 * time.Minute) // when the binding turned ended, as stored
	h.platform.mu.Lock()
	h.platform.healthErr = &upstreamError{Status: 409}
	h.platform.binding = domain.MediaLiveBinding{State: "ended", UpdatedAt: changedAt}
	h.platform.mu.Unlock()
	row := h.repo.only(t)
	for range 10 {
		h.tick()
		h.clock.Advance(time.Minute)
	}
	view, err := h.join.MediaHealth(context.Background(), testTenant, testSession, row.Generation)
	if err != nil || len(view.Unusable) != 1 {
		t.Fatalf("view = %+v %v", view, err)
	}
	if got := view.Unusable[0].LastObservedAt; got == nil || !got.Equal(changedAt) {
		t.Fatalf("ten reads of one stored fact are one observation time (%v), got %v", changedAt, got)
	}
	// a failing provider read keeps the OLD timestamp
	h.platform.mu.Lock()
	h.platform.healthErr = &upstreamError{Status: 502}
	h.platform.mu.Unlock()
	h.clock.Advance(10 * time.Minute)
	h.tick()
	view, _ = h.join.MediaHealth(context.Background(), testTenant, testSession, row.Generation)
	if got := view.Unusable[0].LastObservedAt; got == nil || !got.Equal(changedAt) {
		t.Fatalf("a failed read must not advance the observation: %v", got)
	}
}

func TestADeletedBindingHasNoNewObservationOnRepeatedReads(t *testing.T) {
	h := liveHarness(t)
	h.cfg.LiveGoneDetection = true
	h.rebuild()
	h.platform.mu.Lock()
	h.platform.healthErr, h.platform.bindErr = &upstreamError{Status: 404}, &upstreamError{Status: 404}
	h.platform.mu.Unlock()
	row := h.repo.only(t)
	h.tick()
	first, _ := h.join.MediaHealth(context.Background(), testTenant, testSession, row.Generation)
	seen := *first.Unusable[0].LastObservedAt
	for range 10 {
		h.clock.Advance(time.Minute)
		h.tick()
	}
	view, _ := h.join.MediaHealth(context.Background(), testTenant, testSession, row.Generation)
	if got := view.Unusable[0].LastObservedAt; got == nil || !got.Equal(seen) {
		t.Fatalf("a binding with no timestamp must not manufacture new observations: first %v, now %v", seen, got)
	}
}

// P1-C (round 3): a changing fault reason must not leave a stale interval behind.
func TestAChangedFaultReasonClosesTheOldIntervalAndOpensTheNew(t *testing.T) {
	h := liveHarness(t)
	h.cfg.LiveGoneDetection = true
	h.rebuild()
	h.platform.mu.Lock()
	h.platform.health = domain.MediaLiveHealth{StreamHealth: "bad"}
	h.platform.mu.Unlock()
	h.tick() // ingest_unhealthy opens
	h.platform.mu.Lock()
	h.platform.health, h.platform.healthErr = domain.MediaLiveHealth{}, &upstreamError{Status: 409}
	h.platform.binding = domain.MediaLiveBinding{State: "ended", UpdatedAt: h.clock.Now()}
	h.platform.mu.Unlock()
	h.clock.Advance(10 * time.Second)
	h.tick() // the Live disappears: live_ended_externally must replace it
	var open []domain.MediaInterval
	all := platformIntervals(t, h)
	for _, i := range all {
		if i.EndedAt == nil {
			open = append(open, i)
		}
	}
	if len(all) != 2 || len(open) != 1 || open[0].Reason != domain.MediaReasonLiveEndedExternally {
		t.Fatalf("history must keep the closed ingest_unhealthy interval and open the new reason: %+v", all)
	}
}

// Facebook no longer reports stream_health for API-created Lives: while the Live is published an empty
// reading is unknown, never an ingest failure; an explicit bad value or an ended Live still is.
func TestPublishedLiveWithoutReportedHealthIsUnknownNotUnhealthy(t *testing.T) {
	for name, tc := range map[string]struct {
		health   domain.MediaLiveHealth
		wantOpen bool
	}{
		"live, no health":        {domain.MediaLiveHealth{ProviderStatus: "LIVE"}, false},
		"live_now, no health":    {domain.MediaLiveHealth{ProviderStatus: "live_now"}, false},
		"live, explicit bad":     {domain.MediaLiveHealth{ProviderStatus: "LIVE", StreamHealth: "bad"}, true},
		"stopped, no health":     {domain.MediaLiveHealth{ProviderStatus: "LIVE_STOPPED"}, true},
		"unpublished, no health": {domain.MediaLiveHealth{ProviderStatus: "UNPUBLISHED"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := liveHarness(t)
			h.platform.mu.Lock()
			h.platform.health = tc.health
			h.platform.mu.Unlock()
			h.tick()
			open := false
			for _, i := range platformIntervals(t, h) {
				open = open || (i.EndedAt == nil && i.Reason == "ingest_unhealthy")
			}
			if open != tc.wantOpen {
				t.Fatalf("ingest_unhealthy open=%v, want %v", open, tc.wantOpen)
			}
		})
	}
}
