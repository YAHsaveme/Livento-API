package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	"github.com/twitchtv/twirp"
)

type ledgerRow struct {
	state    string
	attempts int
	next     time.Time
	created  time.Time
	room     string
	lastErr  string
}

// lockingRepo gives memoryRepo what the PostgreSQL repository has: a per-session egress lock whose
// wait HONOURS the context (like pg_advisory_lock on a dedicated connection), the durable egress
// ledger, and a mutex around the maps the racing goroutines touch.
type lockingRepo struct {
	*memoryRepo
	mu                     sync.Mutex
	semMu                  sync.Mutex
	sems                   map[string]chan struct{}
	ledger                 map[string]*ledgerRow // key tenant|session|egress
	lockCalls              atomic.Int32
	failIntent, failRecord atomic.Bool // simulate ledger write failures
}

func newLockingRepo() *lockingRepo {
	return &lockingRepo{memoryRepo: newMemoryRepo(), sems: map[string]chan struct{}{}, ledger: map[string]*ledgerRow{}}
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

func (r *lockingRepo) TransitionWithRuntimeReadiness(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.TransitionWithRuntimeReadiness(ctx, tenantID, sessionID, to, patch, check)
}

func (r *lockingRepo) UpdateSession(ctx context.Context, s *domain.StreamSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.UpdateSession(ctx, s)
}

func (r *lockingRepo) ClaimSessionsForEnding(ctx context.Context, now time.Time, limit int) ([]*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.ClaimSessionsForEnding(ctx, now, limit)
}

func (r *lockingRepo) ClaimStalePreparingSessions(ctx context.Context, now, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.ClaimStalePreparingSessions(ctx, now, cutoff, limit)
}

func (r *lockingRepo) ClaimStaleEndingSessions(ctx context.Context, now, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.memoryRepo.ClaimStaleEndingSessions(ctx, now, cutoff, limit)
}

func (r *lockingRepo) acquire(ctx context.Context, key string) (func(), error) {
	r.lockCalls.Add(1)
	r.semMu.Lock()
	s := r.sems[key]
	if s == nil {
		s = make(chan struct{}, 1)
		r.sems[key] = s
	}
	r.semMu.Unlock()
	select {
	case s <- struct{}{}:
		return func() { <-s }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *lockingRepo) WithEgressLock(ctx context.Context, tenantID, sessionID string, fn func() error) error {
	rel, err := r.acquire(ctx, tenantID+":"+sessionID)
	if err != nil {
		return err
	}
	defer rel()
	return fn()
}

func (r *lockingRepo) WithEgressStartLock(ctx context.Context, tenantID, sessionID string, op func() (*domain.LiveKitEgressInfo, error)) (*domain.LiveKitEgressInfo, error) {
	rel, err := r.acquire(ctx, tenantID+":"+sessionID)
	if err != nil {
		return nil, err
	}
	defer rel()
	return op()
}

func (r *lockingRepo) RecordEgressStarted(_ context.Context, t, s, id, room string) error {
	if r.failRecord.Load() {
		return errors.New("ledger unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := t + "|" + s + "|" + id
	if r.ledger[k] == nil || r.ledger[k].state == "stopped" {
		r.ledger[k] = &ledgerRow{state: "started", created: time.Now(), room: room}
	}
	return nil
}

func (r *lockingRepo) RecordEgressIntent(_ context.Context, t, s, intent, room string) error {
	if r.failIntent.Load() {
		return errors.New("ledger unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ledger[t+"|"+s+"|pending:"+intent] = &ledgerRow{state: "starting", created: time.Now(), room: room}
	return nil
}

func (r *lockingRepo) ResolveEgressIntent(_ context.Context, t, s, intent string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if row := r.ledger[t+"|"+s+"|pending:"+intent]; row != nil {
		row.state = "stopped"
	}
	return nil
}

// SettleEgressRecords mirrors the PostgreSQL rule: rows of a stored room close only for a terminal
// session older than settle; rows without a room never close.
func (r *lockingRepo) SettleEgressRecords(_ context.Context, t, s, room string, settle time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess := r.memoryRepo.sessions[s]
	for k, row := range r.ledger {
		if !strings.HasPrefix(k, t+"|"+s+"|") || row.state == "stopped" || row.room != room {
			continue
		}
		if room != "" && sess != nil && sess.Status.Terminal() && time.Since(row.created) >= settle {
			row.state = "stopped"
		} else {
			row.next = time.Now().Add(settle)
		}
	}
	return nil
}

func (r *lockingRepo) ActiveEgressRecords(_ context.Context, t, s string) ([]domain.EgressRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.EgressRecord
	for k, row := range r.ledger {
		if strings.HasPrefix(k, t+"|"+s+"|") && row.state != "stopped" {
			out = append(out, domain.EgressRecord{EgressID: strings.TrimPrefix(k, t+"|"+s+"|"), RoomName: row.room})
		}
	}
	return out, nil
}

func (r *lockingRepo) MarkEgressStopped(_ context.Context, t, s, room string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, row := range r.ledger {
		if strings.HasPrefix(k, t+"|"+s+"|") && row.room == room {
			row.state = "stopped"
		}
	}
	return nil
}

func (r *lockingRepo) MarkEgressStopPending(_ context.Context, t, s, lastErr string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, row := range r.ledger {
		if strings.HasPrefix(k, t+"|"+s+"|") && row.state != "stopped" {
			row.state, row.attempts, row.lastErr = "stop_pending", row.attempts+1, lastErr
			row.next = time.Now().Add(30 * time.Second * time.Duration(1<<min(row.attempts-1, 5)))
		}
	}
	return nil
}

// ledgerState returns "stopped" when every row is stopped, otherwise the state of an open row.
func (r *lockingRepo) ledgerState(t, s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := ""
	for k, row := range r.ledger {
		if strings.HasPrefix(k, t+"|"+s+"|") && (state == "" || row.state != "stopped") {
			state = row.state
		}
	}
	return state
}

func (r *lockingRepo) ListTerminalEgressToReconcile(_ context.Context, now time.Time, limit int) ([]domain.EgressCleanupItem, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var out []domain.EgressCleanupItem
	for k, row := range r.ledger {
		parts := strings.Split(k, "|")
		sess := r.memoryRepo.sessions[parts[1]]
		if row.state == "stopped" || row.next.After(now) || sess == nil || !sess.Status.Terminal() || seen[parts[1]] || len(out) >= limit {
			continue
		}
		seen[parts[1]] = true
		out = append(out, domain.EgressCleanupItem{TenantID: parts[0], SessionID: parts[1]})
	}
	return out, nil
}

// egressWorld is a LiveKit fake that tracks which egress is active, and doubles as the stream engine.
type egressWorld struct {
	fakeLiveKitClient
	mu             sync.Mutex
	active         map[string]bool
	rooms          map[string]string // egress id -> room it was started in (missing: the default room)
	resolved       string            // the room StopActiveEgress resolves to (the default room unless a test says otherwise)
	stopped        []string
	stopErr        error
	hangStop       bool
	loseResponse   bool
	rejectStart    error                 // a LiveKit error response; no egress is created
	listAfterStart []*lkproto.EgressInfo // what ListEgress returns once a start was attempted
	onStart        func()
	stopActive     atomic.Int32
	terminated     atomic.Int32
	stopAttempt    atomic.Int32
}

func newEgressWorld() *egressWorld {
	return &egressWorld{active: map[string]bool{}, rooms: map[string]string{}}
}

func (w *egressWorld) StartRoomCompositeEgress(ctx context.Context, req liventoLiveKit.EgressOptions) (*lkproto.EgressInfo, error) {
	if w.rejectStart != nil {
		return nil, fmt.Errorf("%w: %w", liventoLiveKit.ErrEgressStartFailed, w.rejectStart)
	}
	info, err := w.fakeLiveKitClient.StartRoomCompositeEgress(ctx, req)
	w.mu.Lock()
	w.active[info.EgressId] = true
	w.rooms[info.EgressId] = req.RoomName
	w.mu.Unlock()
	if w.onStart != nil {
		w.onStart()
	}
	if w.loseResponse {
		return nil, fmt.Errorf("%w: %w", liventoLiveKit.ErrEgressStartFailed, twirp.NewError(twirp.Unavailable, "response lost"))
	}
	return info, err
}

func (w *egressWorld) StopEgress(ctx context.Context, id string) (*lkproto.EgressInfo, error) {
	w.stopAttempt.Add(1)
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

func (w *egressWorld) setStopErr(err error) {
	w.mu.Lock()
	w.stopErr = err
	w.mu.Unlock()
}

func (w *egressWorld) roomOf(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.rooms[id]; r != "" {
		return r
	}
	return defaultRoom
}

// StopEgressInRoom stops the active egress of one explicit room.
func (w *egressWorld) StopEgressInRoom(ctx context.Context, room string) (int, error) {
	w.stopActive.Add(1)
	var errs []error
	n := 0
	for _, id := range w.activeIDs() {
		if w.roomOf(id) != room {
			continue
		}
		n++
		if _, err := w.StopEgress(ctx, id); err != nil {
			errs = append(errs, errors.New("stop egress "+id+": "+err.Error()))
		}
	}
	return n, errors.Join(errs...)
}

// StopActiveEgress lists the room the session RESOLVES to, which is the default room unless the
// test says its AI runtime room is gone (the resolver then falls back to the default).
func (w *egressWorld) StopActiveEgress(ctx context.Context, _, _ string) (int, error) {
	room := w.resolved
	if room == "" {
		room = defaultRoom
	}
	return w.StopEgressInRoom(ctx, room)
}

func (w *egressWorld) TerminateSession(ctx context.Context, t, s string) error {
	w.terminated.Add(1)
	_, err := w.StopActiveEgress(ctx, t, s)
	return err
}

type raceEnv struct {
	repo  *lockingRepo
	world *egressWorld
	lk    *liveKitRuntimeUsecase
	st    domain.StreamUsecase
	sess  *domain.StreamSession
	now   time.Time
}

// defaultRoom is the room of the test session (liventoLiveKit.RoomNameForSession).
var defaultRoom = liventoLiveKit.RoomNameForSession("session-1")

func newRaceEnv(t *testing.T, status domain.StreamStatus) *raceEnv {
	t.Helper()
	now := time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC)
	repo := newLockingRepo()
	sess := createRuntimeTestSession(t, repo.memoryRepo, now, status)
	world := newEgressWorld()
	lk := NewLiveKitRuntimeUsecase(repo, world, LiveKitRuntimeOptions{Clock: fixedClock{now: now}, AllowDirectOutputSecrets: true}).(*liveKitRuntimeUsecase)
	st := NewStreamUsecase(repo, &recordingPublisher{}, world, Options{Clock: fixedClock{now: now}})
	return &raceEnv{repo: repo, world: world, lk: lk, st: st, sess: sess, now: now}
}

func (e *raceEnv) startEgress() (*domain.LiveKitEgressInfo, error) {
	return e.lk.StartEgress(context.Background(), e.sess.TenantID, e.sess.ID, "operator-1", domain.LiveKitStartEgressRequest{
		RTMPURLs: []string{"rtmps://tiktok/live/key"},
	})
}

// leak records an egress for the session as if an earlier start had left it running.
func (e *raceEnv) leak() {
	e.world.mu.Lock()
	e.world.active["EG_leak"] = true
	e.world.mu.Unlock()
	_ = e.repo.RecordEgressStarted(context.Background(), e.sess.TenantID, e.sess.ID, "EG_leak", defaultRoom)
}

func (e *raceEnv) status() domain.StreamStatus {
	s, _ := e.repo.GetSession(context.Background(), e.sess.TenantID, e.sess.ID)
	return s.Status
}

func (e *raceEnv) setSession(status domain.StreamStatus, updatedAt time.Time) {
	e.repo.mu.Lock()
	defer e.repo.mu.Unlock()
	s := e.repo.memoryRepo.sessions[e.sess.ID]
	s.Status, s.UpdatedAt = status, updatedAt
}

// reconcileAt runs the reconciler with a clock far enough ahead that any backoff has expired.
func (e *raceEnv) reconcileAt(clock time.Time) (int, error) {
	st := NewStreamUsecase(e.repo, &recordingPublisher{}, e.world, Options{Clock: fixedClock{now: clock}})
	return st.ReconcileTerminalEgress(context.Background(), 10)
}

// Final-heads review 1 HIGH: the post-start re-check passes, THEN the session is stopped, canceled,
// failed or completed. The transition commits and then stops the egress under the lock the start
// still holds, so it waits for the start and finds the egress.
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
		{"fail_from_runtime", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.FailFromRuntime(context.Background(), e.sess.TenantID, e.sess.ID, domain.RuntimeCallback{Reason: "ai_runtime_start_failed"})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newRaceEnv(t, tc.status)
			done := make(chan error, 1)
			e.lk.afterStartRecheck = func() {
				go func() { done <- tc.run(e) }()
				for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					if e.status() != tc.status {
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

// Review 2 F1/F3 (table): every entry point that makes a session ending or terminal runs the egress
// cleanup, including FailFromRuntime and both sweepers, which the first patch missed.
func TestEveryTerminalPathRunsTheEgressCleanup(t *testing.T) {
	old := time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		status domain.StreamStatus
		run    func(e *raceEnv) error
	}{
		{"request_stop", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.RequestStopSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
			return err
		}},
		{"complete", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.CompleteSession(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.TransitionRequest{})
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
		{"emergency_stop", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.EmergencyStop(context.Background(), e.sess.TenantID, e.sess.ID, "op", domain.EmergencyStopSessionRequest{Reason: "x"})
			return err
		}},
		{"fail_from_runtime", domain.StatusLive, func(e *raceEnv) error {
			_, err := e.st.FailFromRuntime(context.Background(), e.sess.TenantID, e.sess.ID, domain.RuntimeCallback{Reason: "ai_runtime_start_failed"})
			return err
		}},
		{"sweeper_stale_preparing", domain.StatusPreparing, func(e *raceEnv) error {
			e.setSession(domain.StatusPreparing, old)
			_, err := e.st.FailStalePreparingSessions(context.Background(), time.Minute, 10)
			return err
		}},
		{"sweeper_stale_ready", domain.StatusReady, func(e *raceEnv) error {
			e.setSession(domain.StatusReady, old)
			_, err := e.st.FailStaleReadySessions(context.Background(), time.Minute, 10)
			return err
		}},
		{"sweeper_stale_ending", domain.StatusEnding, func(e *raceEnv) error {
			e.setSession(domain.StatusEnding, old)
			_, err := e.st.FailStaleEndingSessions(context.Background(), time.Minute, 10)
			return err
		}},
		{"scheduled_end_claim", domain.StatusLive, func(e *raceEnv) error {
			n, err := e.st.RequestOverdueStops(context.Background(), 10)
			if err == nil && n == nil {
				t.Error("claimed nothing")
			}
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newRaceEnv(t, tc.status)
			e.leak()
			if tc.name == "scheduled_end_claim" {
				end := e.now.Add(-time.Minute)
				e.repo.memoryRepo.sessions[e.sess.ID].ScheduledEndAt = &end
			}
			if err := tc.run(e); err != nil {
				t.Fatalf("%v", err)
			}
			if ids := e.world.activeIDs(); len(ids) != 0 {
				t.Fatalf("%s left egress %v running", tc.name, ids)
			}
		})
	}
}

func (w *egressWorld) ListEgress(ctx context.Context, req liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error) {
	if w.listAfterStart != nil && w.startCalls > 0 {
		return w.listAfterStart, nil
	}
	return w.fakeLiveKitClient.ListEgress(ctx, req)
}

func (r *lockingRepo) allRows() map[string]ledgerRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]ledgerRow{}
	for k, v := range r.ledger {
		out[k] = *v
	}
	return out
}

// ledgerErrors returns every last_error stored in the fake ledger.
func (r *lockingRepo) ledgerErrors() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, row := range r.ledger {
		out = append(out, row.lastErr)
	}
	return out
}
