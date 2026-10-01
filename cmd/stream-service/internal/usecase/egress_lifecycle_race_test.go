package usecase

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// lockingRepo gives memoryRepo what the PostgreSQL repository has: the shared per-session egress
// lock, plus a mutex around the maps the racing goroutines touch.
type lockingRepo struct {
	*memoryRepo
	mu    sync.Mutex
	locks keyedMutex
}

func (r *lockingRepo) GetSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.GetSession(ctx, tenantID, sessionID)
}

func (r *lockingRepo) TransitionSession(ctx context.Context, tenantID, sessionID string, from []domain.StreamStatus, to domain.StreamStatus, patch domain.StatusPatch) (*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.TransitionSession(ctx, tenantID, sessionID, from, to, patch)
}

func (r *lockingRepo) UpdateSession(ctx context.Context, s *domain.StreamSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.UpdateSession(ctx, s)
}

func (r *lockingRepo) WithEgressLock(_ context.Context, tenantID, sessionID string, fn func() error) error {
	defer r.locks.lock(tenantID + ":" + sessionID)()
	return fn()
}

func (r *lockingRepo) WithEgressStartLock(_ context.Context, tenantID, sessionID string, op func() (*domain.LiveKitEgressInfo, error)) (*domain.LiveKitEgressInfo, error) {
	defer r.locks.lock(tenantID + ":" + sessionID)()
	return op()
}

// egressWorld is a LiveKit fake that tracks which egress is active, and doubles as the stream engine.
type egressWorld struct {
	fakeLiveKitClient
	mu       sync.Mutex
	active   map[string]bool
	stopped  []string
	stopErr  error
	hangStop bool
	onStart  func()
}

func newEgressWorld() *egressWorld { return &egressWorld{active: map[string]bool{}} }

func (w *egressWorld) StartRoomCompositeEgress(ctx context.Context, req liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	info, err := w.fakeLiveKitClient.StartRoomCompositeEgress(ctx, req)
	w.mu.Lock()
	w.active[info.EgressId] = true
	w.mu.Unlock()
	if w.onStart != nil {
		w.onStart()
	}
	return info, err
}

func (w *egressWorld) StopEgress(ctx context.Context, id string) (*lkproto.EgressInfo, error) {
	if w.hangStop {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopErr != nil {
		return nil, w.stopErr
	}
	delete(w.active, id)
	w.stopped = append(w.stopped, id)
	return &lkproto.EgressInfo{EgressId: id, Status: lkproto.EgressStatus_EGRESS_COMPLETE}, nil
}

func (w *egressWorld) activeIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var ids []string
	for id := range w.active {
		ids = append(ids, id)
	}
	return ids
}

func (w *egressWorld) StopActiveEgress(ctx context.Context, _, _ string) error {
	var errs []error
	for _, id := range w.activeIDs() {
		if _, err := w.StopEgress(ctx, id); err != nil {
			errs = append(errs, errors.New("stop egress "+id+": "+err.Error()))
		}
	}
	return errors.Join(errs...)
}

func (w *egressWorld) TerminateSession(ctx context.Context, t, s string) error {
	return w.StopActiveEgress(ctx, t, s)
}

type raceEnv struct {
	repo  *lockingRepo
	world *egressWorld
	lk    *liveKitRuntimeUsecase
	st    domain.StreamUsecase
	sess  *domain.StreamSession
}

func newRaceEnv(t *testing.T, status domain.StreamStatus) *raceEnv {
	t.Helper()
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := &lockingRepo{memoryRepo: newMemoryRepo()}
	sess := createRuntimeTestSession(t, repo.memoryRepo, now, status)
	world := newEgressWorld()
	lk := NewLiveKitRuntimeUsecase(repo, world, LiveKitRuntimeOptions{Clock: fixedClock{now: now}, AllowDirectOutputSecrets: true}).(*liveKitRuntimeUsecase)
	st := NewStreamUsecase(repo, &recordingPublisher{}, world, Options{Clock: fixedClock{now: now}})
	return &raceEnv{repo: repo, world: world, lk: lk, st: st, sess: sess}
}

func (e *raceEnv) startEgress() (*domain.LiveKitEgressInfo, error) {
	return e.lk.StartEgress(context.Background(), e.sess.TenantID, e.sess.ID, "operator-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://tiktok/live/key"},
	})
}

// Final-heads review HIGH: the post-start re-check passes, THEN the session is stopped, canceled,
// failed or completed. Those transitions took no egress lock and never stopped the egress, so it
// outlived the session. Now the transition commits and then stops the egress under the lock the
// start still holds, so it waits for the start and finds the egress.
func TestEgressNeverOutlivesTransitionThatLandsAfterTheStartRecheck(t *testing.T) {
	cases := []struct {
		name   string
		status domain.StreamStatus
		run    func(e *raceEnv) error
	}{
		{"request_stop", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.RequestStopSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
			return err
		}},
		{"cancel", domain.StatusReady, func(e *raceEnv) error {
			_, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
			return err
		}},
		{"fail", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.FailSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.FailSessionRequest{Reason: "x"})
			return err
		}},
		{"complete", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.CompleteSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newRaceEnv(t, tc.status)
			done := make(chan error, 1)
			e.lk.afterStartRecheck = func() {
				go func() { done <- tc.run(e) }()
				// Wait until the transition has committed: it is now blocked on the egress lock.
				for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					if s, _ := e.repo.GetSession(context.Background(), e.sess.TenantID, e.sess.ID); s.Status != tc.status {
						return
					}
				}
				t.Error("transition never committed")
			}
			if _, err := e.startEgress(); err != nil {
				t.Fatalf("StartEgress: %v", err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("transition: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("transition did not finish")
			}
			if ids := e.world.activeIDs(); len(ids) != 0 {
				t.Fatalf("egress outlived the session: %v", ids)
			}
		})
	}
}

// A compensating stop that fails is reported with the egress id (never swallowed), and a hung stop
// is bounded by its own deadline instead of holding the egress-lock connection.
func TestCompensatingEgressStopFailureIsSurfacedAndBounded(t *testing.T) {
	endSession := func(e *raceEnv) {
		e.world.onStart = func() {
			s, _ := e.repo.GetSession(context.Background(), e.sess.TenantID, e.sess.ID)
			s.Status = domain.StatusEnded
			_ = e.repo.UpdateSession(context.Background(), s)
		}
	}
	t.Run("error", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusLive)
		endSession(e)
		e.world.stopErr = errors.New("livekit unavailable")
		_, err := e.startEgress()
		if !errors.Is(err, domain.ErrEgressStopFailed) || !strings.Contains(err.Error(), "EG_test") {
			t.Fatalf("err = %v, want ErrEgressStopFailed naming EG_test", err)
		}
	})
	t.Run("hung_stop_is_bounded", func(t *testing.T) {
		old := egressStopTimeout
		egressStopTimeout = 150 * time.Millisecond
		defer func() { egressStopTimeout = old }()
		e := newRaceEnv(t, domain.StatusLive)
		endSession(e)
		e.world.hangStop = true
		start := time.Now()
		_, err := e.startEgress()
		if !errors.Is(err, domain.ErrEgressStopFailed) || time.Since(start) > 3*time.Second {
			t.Fatalf("err = %v after %s, want a bounded ErrEgressStopFailed", err, time.Since(start))
		}
	})
	t.Run("transition_stop_failure_is_surfaced", func(t *testing.T) {
		e := newRaceEnv(t, domain.StatusReady)
		if _, err := e.startEgress(); err != nil {
			t.Fatal(err)
		}
		e.world.stopErr = errors.New("livekit unavailable")
		_, err := e.st.CancelSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
		if !errors.Is(err, domain.ErrEgressStopFailed) {
			t.Fatalf("err = %v, want ErrEgressStopFailed", err)
		}
		if s, _ := e.repo.GetSession(context.Background(), e.sess.TenantID, e.sess.ID); s.Status != domain.StatusCanceled {
			t.Fatalf("status = %s, the committed transition must stay canceled", s.Status)
		}
	})
}
