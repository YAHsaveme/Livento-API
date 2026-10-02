package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// F2: a publish that may have reached Facebook but never became a committed business LIVE must end
// with no broadcasting Live and no running egress, or stay an audited, retried unresolved row.

func (h *joinHarness) broadcasting() bool {
	h.platform.mu.Lock()
	defer h.platform.mu.Unlock()
	return h.platform.live
}

func (h *joinHarness) egressRunning() bool {
	h.lk.mu.Lock()
	defer h.lk.mu.Unlock()
	return h.lk.egress["EG_1"] != nil && h.lk.egress["EG_1"].Status == lkproto.EgressStatus_EGRESS_ACTIVE
}

func (h *joinHarness) counts() (end, stop int) {
	h.platform.mu.Lock()
	end = h.platform.endCalls
	h.platform.mu.Unlock()
	h.lk.mu.Lock()
	stop = len(h.lk.stopCalls)
	h.lk.mu.Unlock()
	return
}

func (h *joinHarness) setEndErr(err error) {
	h.platform.mu.Lock()
	h.platform.endErr = err
	h.platform.mu.Unlock()
}

func recoveryHarness(t *testing.T) *joinHarness {
	h := newJoinHarness(t, func(h *joinHarness) { h.platform.track = true })
	h.toReady()
	mergeMediaReadiness(h)
	if h.sessions.memoryRepo.sessions[testSession].Status != domain.StatusReady {
		t.Fatal("setup: session is not READY")
	}
	return h
}

func TestPublishRecoveryAmbiguities(t *testing.T) {
	const persistCase = "persistence of the published state fails"
	cases := []struct {
		name  string
		setup func(h *joinHarness)
	}{
		{"publish sent, response lost", func(h *joinHarness) {
			h.platform.publishErr, h.platform.effect = errors.New("response lost"), true
		}},
		{"confirmation GET fails after publish", func(h *joinHarness) {
			h.platform.publishErr, h.platform.effect = errors.New("verify Facebook live publish result: unavailable"), true
		}},
		{"published but not confirmed LIVE and the end attempt fails", func(h *joinHarness) {
			h.platform.publishState = domain.MediaPlatformBindingBound
			h.platform.effect, h.platform.live, h.platform.endErr = true, true, errors.New("end failed")
		}},
		{persistCase, func(h *joinHarness) {
			h.repo.saveHook = func(m *domain.P0MediaSession) error {
				if m.LiveConfirmedAt != nil {
					return errors.New("database unavailable")
				}
				return nil
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := recoveryHarness(t)
			c.setup(h)
			if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err == nil {
				t.Fatal("setup: the ambiguous publish must fail PrepareGoLive")
			}
			if !h.broadcasting() {
				t.Fatal("setup: the Live must be broadcasting for this case")
			}
			// Inside the grace: nothing is torn down yet (a GoLive may still be running).
			h.tick()
			if _, stop := h.counts(); stop != 0 {
				t.Fatalf("recovery ran inside the grace: stop=%d", stop)
			}
			h.clock.Advance(2 * time.Minute) // grace and the stale lease have passed
			h.setEndErr(nil)
			h.repo.saveHook = nil
			h.tick()
			if h.broadcasting() || h.egressRunning() {
				t.Fatalf("left behind: broadcasting=%v egress running=%v", h.broadcasting(), h.egressRunning())
			}
			row := h.repo.only(t)
			if row.State != domain.MediaStateCleaned || row.Cleanup.Refs["recovery"] != "ended_by_publish_recovery" {
				t.Fatalf("state=%s refs=%v, want cleaned with an audited recovery marker", row.State, row.Cleanup.Refs)
			}
			// Double reconcile: nothing is ended or stopped again.
			end, stop := h.counts()
			h.clock.Advance(time.Minute)
			h.tick()
			h.tick()
			if e2, s2 := h.counts(); e2 != end || s2 != stop {
				t.Fatalf("second reconcile repeated work: end %d->%d stop %d->%d", end, e2, stop, s2)
			}
			if stop != 1 {
				t.Fatalf("egress stopped %d times, want exactly once", stop)
			}
		})
	}
}

func TestPublishRecoveryUnresolvedIsRetriedAcrossRestartsWithoutRepeatingDoneSteps(t *testing.T) {
	h := recoveryHarness(t)
	h.platform.publishErr, h.platform.effect = errors.New("response lost"), true
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err == nil {
		t.Fatal("setup")
	}
	h.setEndErr(errors.New("facebook unavailable")) // the end keeps failing: unresolved, retried
	h.clock.Advance(2 * time.Minute)
	for i := 0; i < h.cfg.MaxCleanupAttempts+3; i++ { // far beyond the capped cleanup: this one never gives up
		_ = h.join.ProcessSession(context.Background(), testTenant, testSession)
		h.clock.Advance(6 * time.Minute) // past the 5 minute backoff cap
	}
	row := h.repo.only(t)
	if row.State != domain.MediaStateCleaning || !h.broadcasting() {
		t.Fatalf("state=%s broadcasting=%v: an unresolved recovery must stay open and retried", row.State, h.broadcasting())
	}
	if row.Cleanup.Refs["egress"] != "stopped" || row.Cleanup.Refs["platform_live"] != "error" || row.Cleanup.Attempts < 3 {
		t.Fatalf("refs=%v attempts=%d", row.Cleanup.Refs, row.Cleanup.Attempts)
	}
	_, stopsBefore := h.counts()
	// The worker restarts (a new join over the same repository) and Facebook recovers.
	h.setEndErr(nil)
	h.rebuild()
	h.clock.Advance(time.Minute)
	h.tick()
	if _, stops := h.counts(); stops != stopsBefore {
		t.Fatalf("the egress step was repeated after restart: %d -> %d", stopsBefore, stops)
	}
	if h.broadcasting() || h.repo.only(t).State != domain.MediaStateCleaned {
		t.Fatalf("broadcasting=%v state=%s after recovery", h.broadcasting(), h.repo.only(t).State)
	}
}

func TestPublishRecoveryClearsTheMarkerWhenFacebookNeverPublished(t *testing.T) {
	h := recoveryHarness(t)
	h.platform.publishErr = errors.New("rejected") // definite: the Live stays UNPUBLISHED
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err == nil {
		t.Fatal("setup")
	}
	h.clock.Advance(2 * time.Minute)
	h.tick()
	end, stop := h.counts()
	row := h.repo.only(t)
	if end != 0 || stop != 0 || row.PublishRequestedAt != nil || row.State != domain.MediaStateReady || row.Cleanup.Refs["recovery"] != "publish_not_applied" {
		t.Fatalf("end=%d stop=%d state=%s marker=%v refs=%v: an unpublished Live must keep its READY session and egress", end, stop, row.State, row.PublishRequestedAt, row.Cleanup.Refs)
	}
	if !h.egressRunning() {
		t.Fatal("the egress of a READY session was stopped")
	}
}

func TestPublishRecoveryLeavesALiveSessionAlone(t *testing.T) {
	h := recoveryHarness(t)
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	h.setStatus(domain.StatusLive) // the business LIVE committed
	h.clock.Advance(5 * time.Minute)
	h.tick()
	if end, stop := h.counts(); end != 0 || stop != 0 || !h.broadcasting() {
		t.Fatalf("a committed LIVE was torn down: end=%d stop=%d", end, stop)
	}
}

// F3 at the join: reconcilers racing over the same row end the Live exactly once.
func TestConcurrentCleanupEndsTheLiveExactlyOnce(t *testing.T) {
	h := recoveryHarness(t)
	if err := h.join.PrepareGoLive(context.Background(), testTenant, testSession); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.join.FaultCleanup(context.Background(), testTenant, testSession, "golive_transition_failed")
		}()
	}
	wg.Wait()
	if end, stop := h.counts(); end != 1 || stop != 1 {
		t.Fatalf("end=%d stop=%d, want exactly one each", end, stop)
	}
}

// F3: A claims, its lease expires, B claims and finishes the cleanup, A resumes and saves: rejected,
// and B state stands (shown with the in-memory double; the PostgreSQL repository has its own test).
func TestStaleClaimSaveIsRejectedAndChangesNothing(t *testing.T) {
	h := recoveryHarness(t)
	id := domain.MediaIdentity{TenantID: testTenant, StreamSessionID: testSession, RuntimeSessionID: testRuntimeID, Generation: testGeneration}
	a, ok, err := h.repo.ClaimMediaSession(context.Background(), id, h.clock.Now(), 45*time.Second)
	if err != nil || !ok {
		t.Fatal(err)
	}
	h.clock.Advance(time.Minute)
	b, ok, err := h.repo.ClaimMediaSession(context.Background(), id, h.clock.Now(), 45*time.Second)
	if err != nil || !ok {
		t.Fatal(err)
	}
	b.State = domain.MediaStateCleaned
	b.Cleanup.Refs["egress"] = "stopped"
	if err := h.repo.SaveMediaSession(context.Background(), b, false); err != nil {
		t.Fatal(err)
	}
	a.State = domain.MediaStateReady
	a.Cleanup.Refs["egress"] = "error"
	if err := h.repo.SaveMediaSession(context.Background(), a, true); !errors.Is(err, domain.ErrMediaClaimStale) {
		t.Fatalf("stale save = %v, want ErrMediaClaimStale", err)
	}
	got := h.repo.only(t)
	if got.State != domain.MediaStateCleaned || got.Cleanup.Refs["egress"] != "stopped" {
		t.Fatalf("the stale save overwrote B: state=%s refs=%v", got.State, got.Cleanup.Refs)
	}
	if _, ok, _ := h.repo.ClaimMediaSession(context.Background(), id, h.clock.Now(), time.Second); ok {
		t.Fatal("the stale release cleared the lease of B")
	}
}
