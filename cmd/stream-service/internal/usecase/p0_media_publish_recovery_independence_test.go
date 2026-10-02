package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// F2 round 2: the publish recovery depends only on the durable intent in the row. It does not depend
// on the runtime still being active, the binding still being valid, or the row being of the current
// generation, and it never gives up (the row never turns failed while a Live may be broadcasting).

func ambiguousPublish(t *testing.T, h *joinHarness) {
	t.Helper()
	h.platform.publishErr, h.platform.effect = errors.New("response lost"), true
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err == nil {
		t.Fatal("setup: the ambiguous publish must fail")
	}
	if !h.broadcasting() {
		t.Fatal("setup: the Live must be broadcasting")
	}
	h.clock.Advance(2 * time.Minute)
}

func (h *joinHarness) setRuntime(mutate func(info *domain.RuntimeMediaInfo)) {
	key := testTenant + "/" + testSession
	info := h.repo.runtime[key]
	mutate(&info)
	h.repo.runtime[key] = info
}

func assertEndedOnce(t *testing.T, h *joinHarness) {
	t.Helper()
	if h.broadcasting() || h.egressRunning() {
		t.Fatalf("left behind: broadcasting=%v egress running=%v", h.broadcasting(), h.egressRunning())
	}
	if _, stop := h.counts(); stop != 1 {
		t.Fatalf("egress stopped %d times, want exactly once", stop)
	}
	if row := h.repo.only(t); row.State != domain.MediaStateCleaned {
		t.Fatalf("state = %s, want cleaned", row.State)
	}
}

func TestPublishRecoveryAfterTheRuntimeBecameInactive(t *testing.T) {
	for _, status := range []string{"stopped", "failed", "stopping"} {
		t.Run(status, func(t *testing.T) {
			h := recoveryHarness(t)
			ambiguousPublish(t, h)
			h.setRuntime(func(i *domain.RuntimeMediaInfo) { i.Status = status })
			h.tick()
			assertEndedOnce(t, h)
			h.tick()
			h.tick()
			assertEndedOnce(t, h)
		})
	}
	t.Run("runtime row gone", func(t *testing.T) {
		h := recoveryHarness(t)
		ambiguousPublish(t, h)
		delete(h.repo.runtime, testTenant+"/"+testSession)
		h.tick()
		assertEndedOnce(t, h)
	})
}

func TestPublishRecoveryAfterTheBindingWasInvalidated(t *testing.T) {
	h := recoveryHarness(t)
	ambiguousPublish(t, h)
	// The binding is fenced (reconciliation required): the platform refuses health and end.
	invalid := &upstreamError{Status: 409, Code: "FACEBOOK_LIVE_STATE_INCOMPATIBLE"}
	h.platform.mu.Lock()
	h.platform.healthErr, h.platform.endErr = invalid, invalid
	h.platform.mu.Unlock()
	h.setRuntime(func(i *domain.RuntimeMediaInfo) { i.Status = "stopped" })

	h.tryTick() // unresolved: audited, retried with backoff, egress stopped once
	row := h.repo.only(t)
	if row.State != domain.MediaStateCleaning || row.Cleanup.Refs["egress"] != "stopped" || row.Cleanup.Refs["next_attempt_at"] == "" || !h.broadcasting() {
		t.Fatalf("state=%s refs=%v broadcasting=%v: want an open, backed-off recovery", row.State, row.Cleanup.Refs, h.broadcasting())
	}
	end1, stop1 := h.counts()
	h.tryTick() // inside the backoff: no new attempt, nothing repeated
	if end2, stop2 := h.counts(); end2 != end1 || stop2 != stop1 {
		t.Fatalf("retried inside the backoff: end %d->%d stop %d->%d", end1, end2, stop1, stop2)
	}
	for i := 0; i < 8; i++ { // far beyond MaxCleanupAttempts: never failed, never dropped
		h.clock.Advance(6 * time.Minute)
		h.tryTick()
	}
	if row := h.repo.only(t); row.State != domain.MediaStateCleaning {
		t.Fatalf("state = %s after many failed attempts, want cleaning", row.State)
	}
	// The binding is reconciled: the next due attempt ends the Live without stopping the egress again.
	h.platform.mu.Lock()
	h.platform.healthErr, h.platform.endErr = nil, nil
	h.platform.mu.Unlock()
	h.clock.Advance(6 * time.Minute)
	h.tick()
	assertEndedOnce(t, h)
}

func TestPublishRecoveryAfterTheGenerationWasSuperseded(t *testing.T) {
	h := recoveryHarness(t)
	ambiguousPublish(t, h)
	h.setRuntime(func(i *domain.RuntimeMediaInfo) { // a newer generation is now the bound one
		i.RowID, i.RuntimeSessionID = "gen-2", "rt-2"
		i.Metadata = map[string]any{
			"execution_contract": i.Metadata["execution_contract"], "execution_generation": "gen-2",
			"merchant_binding": map[string]any{"generation": "gen-2", "runtime_session_id": "rt-2"},
		}
	})
	h.setEndErr(errors.New("facebook unavailable")) // and ending keeps failing for a long while
	for i := 0; i < h.cfg.MaxCleanupAttempts+4; i++ {
		_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
		h.clock.Advance(6 * time.Minute)
	}
	for _, row := range h.repo.all() {
		if row.Generation == testGeneration && row.State == domain.MediaStateFailed {
			t.Fatal("the superseded generation went terminal failed with a publish outstanding")
		}
	}
	h.setEndErr(nil)
	h.clock.Advance(6 * time.Minute)
	_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
	if h.broadcasting() {
		t.Fatal("the superseded generation's Live was never ended")
	}
	if _, stop := h.counts(); stop != 1 {
		t.Fatalf("egress stopped %d times, want exactly once", stop)
	}
}

func TestTerminalSessionCleanupWithAPublishNeverTurnsFailed(t *testing.T) {
	h := recoveryHarness(t)
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	h.setStatus(domain.StatusLive)
	h.setStatus(domain.StatusEnding)
	h.setEndErr(&upstreamError{Status: 409, Code: "FACEBOOK_LIVE_STATE_INCOMPATIBLE"}) // an unknown provider status
	for i := 0; i < h.cfg.MaxCleanupAttempts+4; i++ {
		_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
		h.clock.Advance(6 * time.Minute)
	}
	if row := h.repo.only(t); row.State == domain.MediaStateFailed || !h.broadcasting() {
		t.Fatalf("state=%s broadcasting=%v: the unresolved end must stay open", row.State, h.broadcasting())
	}
	h.setEndErr(nil)
	h.clock.Advance(6 * time.Minute)
	h.tick()
	if h.broadcasting() || h.repo.only(t).State != domain.MediaStateCleaned {
		t.Fatalf("broadcasting=%v state=%s", h.broadcasting(), h.repo.only(t).State)
	}
}

func TestUnknownProviderStatusIsRetriedWithBoundedBackoff(t *testing.T) {
	h := recoveryHarness(t)
	ambiguousPublish(t, h)
	h.setEndErr(&upstreamError{Status: 409, Code: "FACEBOOK_LIVE_STATE_INCOMPATIBLE"})
	h.tryTick()
	first, _ := h.counts()
	for i := 0; i < 4; i++ { // ticks inside the 5 s backoff window: no new attempts
		h.clock.Advance(time.Second)
		h.tryTick()
	}
	if again, _ := h.counts(); again != first {
		t.Fatalf("End retried %d times inside the backoff", again-first)
	}
	var waits []time.Duration
	for i := 1; i <= 12; i++ {
		waits = append(waits, h.join.cleanupBackoff(i))
	}
	if waits[0] != 5*time.Second || waits[1] != 10*time.Second || waits[len(waits)-1] != 5*time.Minute {
		t.Fatalf("backoff = %v, want 5s doubling to a 5 minute cap", waits)
	}
	if got := errClass(&upstreamError{Status: 409, Code: "FACEBOOK_LIVE_STATE_INCOMPATIBLE"}); got != "upstream_409_FACEBOOK_LIVE_STATE_INCOMPATIBLE" {
		t.Fatalf("class = %s", got)
	}
}

// tryTick runs one worker pass and ignores its (expected) step errors.
func (h *joinHarness) tryTick() {
	_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
}
