package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
)

// Test doubles for the P0-FB-010 media join. Every one is a labeled double:
// no LiveKit, LemonSlice, Meta or Runtime service is ever contacted.

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *stepClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// memMediaRepo is a DOUBLE of the PostgreSQL P0 media repository (same lease
// and uniqueness semantics; the real repository is covered by the PostgreSQL
// integration test).
type memMediaRepo struct {
	mu        sync.Mutex
	rows      map[string]*domain.P0MediaSession
	runtime   map[string]domain.RuntimeMediaInfo
	p0        map[string]bool
	intervals []domain.MediaInterval
	open      map[string]int
	lease     map[string]time.Time
	tokens    map[string]string
	nextToken int
	saveHook  func(m *domain.P0MediaSession) error
	lastOK    map[string]time.Time
	clock     *stepClock
}

func newMemMediaRepo(clock *stepClock) *memMediaRepo {
	return &memMediaRepo{rows: map[string]*domain.P0MediaSession{}, runtime: map[string]domain.RuntimeMediaInfo{},
		p0: map[string]bool{}, open: map[string]int{}, lease: map[string]time.Time{}, tokens: map[string]string{}, clock: clock}
}

func rowKey(id domain.MediaIdentity) string {
	return id.TenantID + "/" + id.StreamSessionID + "/" + id.Generation
}

func cloneRow(r *domain.P0MediaSession) *domain.P0MediaSession {
	c := *r
	c.Cleanup.Refs = map[string]string{}
	for k, v := range r.Cleanup.Refs {
		c.Cleanup.Refs[k] = v
	}
	return &c
}

func (r *memMediaRepo) IsFacebookP0(_ context.Context, tenantID, sessionID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.p0[tenantID+"/"+sessionID], nil
}

func (r *memMediaRepo) LoadRuntimeMedia(_ context.Context, tenantID, sessionID string) (domain.RuntimeMediaInfo, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	info, ok := r.runtime[tenantID+"/"+sessionID]
	return info, ok, nil
}

func (r *memMediaRepo) ListMediaWork(context.Context, int) ([]domain.MediaWorkItem, error) {
	return nil, nil
}

func (r *memMediaRepo) ListMediaSessions(_ context.Context, tenantID, sessionID string) ([]*domain.P0MediaSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*domain.P0MediaSession
	for _, row := range r.rows {
		if row.TenantID == tenantID && row.StreamSessionID == sessionID {
			out = append(out, cloneRow(row))
		}
	}
	return out, nil
}

func (r *memMediaRepo) ClaimMediaSession(_ context.Context, id domain.MediaIdentity, now time.Time, lease time.Duration) (*domain.P0MediaSession, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[rowKey(id)]
	if !ok {
		row = &domain.P0MediaSession{ID: rowKey(id), MediaIdentity: id, State: domain.MediaStatePending,
			Cleanup: domain.MediaCleanup{Status: domain.MediaCleanupPending, Refs: map[string]string{}}, StateEnteredAt: now, CreatedAt: now}
		r.rows[rowKey(id)] = row
	}
	if leaseUntil, held := r.lease[rowKey(id)]; held && leaseUntil.After(now) {
		return nil, false, nil
	}
	r.lease[rowKey(id)] = now.Add(lease)
	r.nextToken++
	r.tokens[rowKey(id)] = fmt.Sprintf("claim-%d", r.nextToken)
	claimed := cloneRow(row)
	claimed.ClaimToken = r.tokens[rowKey(id)]
	return claimed, true, nil
}

func (r *memMediaRepo) SaveMediaSession(_ context.Context, m *domain.P0MediaSession, release bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[rowKey(m.MediaIdentity)]
	if !ok {
		return domain.ErrMediaSessionNotFound
	}
	if m.ClaimToken == "" || m.ClaimToken != r.tokens[rowKey(m.MediaIdentity)] {
		return domain.ErrMediaClaimStale
	}
	if r.saveHook != nil {
		if err := r.saveHook(m); err != nil {
			return err
		}
	}
	evidence := row.MediaEvidenceID
	stored := cloneRow(m)
	stored.ClaimToken = ""
	if evidence != "" { // never rewritten by Save
		stored.MediaEvidenceID, stored.OpeningTurnID, stored.MediaUtteranceID, stored.FirstBroadcastAt =
			evidence, row.OpeningTurnID, row.MediaUtteranceID, row.FirstBroadcastAt
	}
	r.rows[rowKey(m.MediaIdentity)] = stored
	if release {
		delete(r.lease, rowKey(m.MediaIdentity))
		delete(r.tokens, rowKey(m.MediaIdentity))
	}
	return nil
}

func (r *memMediaRepo) RecordMediaEvidence(_ context.Context, id domain.MediaIdentity, evidenceID, turn, utterance string, at time.Time) (*domain.P0MediaSession, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[rowKey(id)]
	if !ok {
		return nil, false, domain.ErrMediaSessionNotFound
	}
	if row.MediaEvidenceID != "" {
		return cloneRow(row), false, nil
	}
	row.MediaEvidenceID, row.OpeningTurnID, row.MediaUtteranceID, row.FirstBroadcastAt = evidenceID, turn, utterance, &at
	return cloneRow(row), true, nil
}

func (r *memMediaRepo) OpenMediaInterval(_ context.Context, id domain.MediaIdentity, source, reason string, at, observedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := rowKey(id) + "/" + source
	if index, isOpen := r.open[key]; isOpen {
		if r.intervals[index].Reason == reason {
			if !observedAt.IsZero() && (r.intervals[index].LastObservedAt == nil || observedAt.After(*r.intervals[index].LastObservedAt)) {
				seen := observedAt
				r.intervals[index].LastObservedAt = &seen
			}
			return nil
		}
		end := at // a changed reason closes the old interval and opens the new one
		r.intervals[index].EndedAt = &end
		delete(r.open, key)
	}
	seen := at
	if !observedAt.IsZero() {
		seen = observedAt
	}
	r.intervals = append(r.intervals, domain.MediaInterval{Source: source, Reason: reason, StartedAt: at, LastObservedAt: &seen})
	r.open[key] = len(r.intervals) - 1
	return nil
}

func (r *memMediaRepo) CloseMediaInterval(_ context.Context, id domain.MediaIdentity, source string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := rowKey(id) + "/" + source
	if index, isOpen := r.open[key]; isOpen {
		end := at
		r.intervals[index].EndedAt = &end
		delete(r.open, key)
	}
	return nil
}

func (r *memMediaRepo) MarkMediaObservedOK(_ context.Context, id domain.MediaIdentity, source string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastOK == nil {
		r.lastOK = map[string]time.Time{}
	}
	if key := rowKey(id) + "/" + source; at.After(r.lastOK[key]) {
		r.lastOK[key] = at
	}
	return nil
}

func (r *memMediaRepo) MediaLastObserved(_ context.Context, id domain.MediaIdentity) (media, platform *time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.rows[rowKey(id)]; !ok {
		return nil, nil, domain.ErrMediaSessionNotFound
	}
	if at, ok := r.lastOK[rowKey(id)+"/"+domain.MediaSourceMedia]; ok {
		media = &at
	}
	if at, ok := r.lastOK[rowKey(id)+"/"+domain.MediaSourcePlatform]; ok {
		platform = &at
	}
	return media, platform, nil
}

func (r *memMediaRepo) ListMediaIntervals(context.Context, domain.MediaIdentity) ([]domain.MediaInterval, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.MediaInterval(nil), r.intervals...), nil
}

func (r *memMediaRepo) GetMediaEvidence(context.Context, string, string) (*domain.MediaEvidence, error) {
	return nil, domain.ErrMediaSessionNotFound
}

func (r *memMediaRepo) all() []*domain.P0MediaSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*domain.P0MediaSession
	for _, row := range r.rows {
		out = append(out, cloneRow(row))
	}
	return out
}

func (r *memMediaRepo) only(t *testing.T) *domain.P0MediaSession {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.rows) != 1 {
		t.Fatalf("media rows = %d, want exactly one", len(r.rows))
	}
	for _, row := range r.rows {
		return cloneRow(row)
	}
	return nil
}

// fakeLK is a DOUBLE of the LiveKit server API.
type fakeLK struct {
	mu               sync.Mutex
	host             string
	participants     map[string][]*lkproto.ParticipantInfo
	egress           map[string]*lkproto.EgressInfo
	stopCalls        []string
	stopErr          error
	listErr          error
	participantCalls int
	participantHook  func(int) []*lkproto.ParticipantInfo
}

func (f *fakeLK) Host() string { return f.host }
func (f *fakeLK) ListParticipants(_ context.Context, room string) ([]*lkproto.ParticipantInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.participantCalls++
	if f.participantHook != nil {
		return f.participantHook(f.participantCalls), nil
	}
	return f.participants[room], nil
}
func (f *fakeLK) ListEgress(_ context.Context, opts liventoLiveKit.EgressListOptions) ([]*lkproto.EgressInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []*lkproto.EgressInfo
	for id, info := range f.egress {
		if opts.EgressID == "" || opts.EgressID == id {
			out = append(out, info)
		}
	}
	return out, nil
}
func (f *fakeLK) StopEgress(_ context.Context, id string) (*lkproto.EgressInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls = append(f.stopCalls, id)
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	if info, ok := f.egress[id]; ok {
		info.Status = lkproto.EgressStatus_EGRESS_COMPLETE
	}
	return &lkproto.EgressInfo{EgressId: id}, nil
}
func (f *fakeLK) setEgress(id string, status lkproto.EgressStatus, stream lkproto.StreamInfo_Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.egress[id] = &lkproto.EgressInfo{EgressId: id, Status: status, StreamResults: []*lkproto.StreamInfo{{Status: stream}}}
}

func participant(identity string, tracks ...*lkproto.TrackInfo) *lkproto.ParticipantInfo {
	return &lkproto.ParticipantInfo{Identity: identity, State: lkproto.ParticipantInfo_ACTIVE, Tracks: tracks}
}
func videoTrack(sid string) *lkproto.TrackInfo {
	return &lkproto.TrackInfo{Sid: sid, Type: lkproto.TrackType_VIDEO}
}
func audioTrack(sid string) *lkproto.TrackInfo {
	return &lkproto.TrackInfo{Sid: sid, Type: lkproto.TrackType_AUDIO}
}

// fakeEgressStarter is a DOUBLE of the internal StartMediaEgress entry point.
type fakeEgressStarter struct {
	mu       sync.Mutex
	calls    int
	err      error
	inactive bool
	lk       *fakeLK
}

func (f *fakeEgressStarter) StartMediaEgress(_ context.Context, _, _, destinationID string) (*domain.LiveKitEgressInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	id := "EG_1"
	if !f.inactive {
		f.lk.setEgress(id, lkproto.EgressStatus_EGRESS_ACTIVE, lkproto.StreamInfo_ACTIVE)
	} else {
		f.lk.setEgress(id, lkproto.EgressStatus_EGRESS_STARTING, lkproto.StreamInfo_ACTIVE)
	}
	return &domain.LiveKitEgressInfo{EgressID: id}, nil
}

// fakePlatform is a DOUBLE of the platform-connector Facebook Live routes and
// of Facebook ingest health.
type fakePlatform struct {
	mu                             sync.Mutex
	binding                        domain.MediaLiveBinding
	health                         domain.MediaLiveHealth
	bindErr, healthErr, publishErr error
	endErr                         error
	publishState                   string
	// effect: a failing Publish nevertheless reached Facebook (response lost / confirmation failed).
	// track: LiveHealth reports the provider status of the modelled Live.
	effect, track, live               bool
	publishCalls, endCalls, bindCalls int
	healthCalls                       int
}

func (f *fakePlatform) LiveBinding(context.Context, string, string) (domain.MediaLiveBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bindCalls++
	return f.binding, f.bindErr
}
func (f *fakePlatform) LiveHealth(context.Context, string, string) (domain.MediaLiveHealth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.healthCalls++
	h := f.health
	if f.track {
		h.ProviderStatus = "UNPUBLISHED"
		if f.live {
			h.ProviderStatus = "LIVE_NOW"
		}
	}
	return h, f.healthErr
}
func (f *fakePlatform) Publish(context.Context, string, string) (domain.MediaLiveBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.publishCalls++
	if f.effect {
		f.live = true
	}
	if f.publishErr != nil {
		return domain.MediaLiveBinding{}, f.publishErr
	}
	f.live = true
	b := f.binding
	b.State = f.publishState
	return b, nil
}
func (f *fakePlatform) End(context.Context, string, string) (domain.MediaLiveBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endCalls++
	if f.endErr == nil {
		f.live = false
	}
	return f.binding, f.endErr
}

// fakeRuntime is a DOUBLE of ai-connector's internal evidence routes over a
// fake Runtime: it accepts evidence per the executioncontract reducer.
type fakeRuntime struct {
	mu             sync.Mutex
	view           domain.MediaExecutionView
	getErr         error
	readyCalls     int // new applications only; replays are idempotent
	submitCalls    int
	broadcastCalls int
	readyErr       error
	broadcastErr   error
	lastReady      domain.RuntimeReadyEvidence
	lastBroadcast  domain.FirstBroadcastEvidence
	readyMedia     *executioncontract.MediaReadiness
	startCommandID string
	afterReady     func() error
}

func (f *fakeRuntime) GetExecution(context.Context, string, string) (domain.MediaExecutionView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.view, f.getErr
}
func (f *fakeRuntime) SubmitRuntimeReady(_ context.Context, _, _ string, e domain.RuntimeReadyEvidence) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitCalls++
	if f.readyErr != nil {
		return f.readyErr
	}
	if e.ExpectedGeneration != f.view.Identity.Generation {
		return &domain.MediaEvidenceError{Code: "stale_generation"}
	}
	media := &executioncontract.MediaReadiness{ReadinessID: e.ReadinessID, DestinationID: e.DestinationID,
		SourceID: e.SourceID, MediaReady: e.MediaReady, PlatformReady: e.PlatformReady}
	if f.view.RuntimeReady && f.readyMedia != nil && *f.readyMedia == *media {
		return nil
	}
	id := executioncontract.Identity{TenantID: f.view.Identity.TenantID, BusinessSessionID: f.view.Identity.StreamSessionID,
		RuntimeSessionID: f.view.Identity.RuntimeSessionID, Generation: f.view.Identity.Generation}
	state := executioncontract.State{Identity: id, Phase: executioncontract.Phase(f.view.Phase), RuntimeReady: f.view.RuntimeReady,
		MediaReadiness: f.readyMedia, StartCommandID: f.startCommandID, OpeningTurnID: f.view.OpeningTurnID,
		FirstBroadcast: f.view.FirstBroadcast, FirstPlayableEvidenceID: f.view.FirstPlayableEvidenceID}
	if _, err := executioncontract.Apply(state, executioncontract.Evidence{Identity: id, Sequence: 1,
		Kind: executioncontract.RuntimeReady, Phase: executioncontract.Ready, MediaReadiness: media}); err != nil {
		code, _, _ := strings.Cut(err.Error(), ":")
		return &domain.MediaEvidenceError{Code: code}
	}
	f.readyCalls++
	f.lastReady = e
	f.readyMedia = media
	f.view.Phase = string(executioncontract.Ready)
	f.view.RuntimeReady, f.view.ReadinessID = true, e.ReadinessID
	if f.afterReady != nil {
		return f.afterReady()
	}
	return nil
}
func (f *fakeRuntime) SubmitFirstBroadcast(_ context.Context, _, _ string, e domain.FirstBroadcastEvidence) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broadcastCalls++
	if f.broadcastErr != nil {
		return f.broadcastErr
	}
	if f.view.FirstBroadcast {
		return &domain.MediaEvidenceError{Code: "already_live"}
	}
	f.lastBroadcast = e
	f.view.FirstBroadcast, f.view.FirstPlayableEvidenceID = true, e.MediaEvidenceID
	return nil
}

// readyRecorder is a DOUBLE of stream-service's READY trigger.
type readyRecorder struct {
	mu    sync.Mutex
	calls int
	err   error
	repo  *lockedSessions
}

// lockedSessions serializes the shared memoryRepo double for concurrent tests.
type lockedSessions struct {
	*memoryRepo
	mu sync.Mutex
}

func (l *lockedSessions) GetSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.memoryRepo.GetSession(ctx, tenantID, sessionID)
}

func (l *lockedSessions) TransitionSession(ctx context.Context, tenantID, sessionID string, from []domain.StreamStatus, to domain.StreamStatus, patch domain.StatusPatch) (*domain.StreamSession, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.memoryRepo.TransitionSession(ctx, tenantID, sessionID, from, to, patch)
}

func (r *readyRecorder) ConfirmRuntimeReady(ctx context.Context, tenantID, sessionID string, cb domain.RuntimeCallback) (*domain.StreamSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.repo.TransitionSession(ctx, tenantID, sessionID, []domain.StreamStatus{domain.StatusPreparing}, domain.StatusReady, domain.StatusPatch{})
}

type joinHarness struct {
	t        *testing.T
	clock    *stepClock
	repo     *memMediaRepo
	sessions *lockedSessions
	lk       *fakeLK
	egress   *fakeEgressStarter
	platform *fakePlatform
	runtime  *fakeRuntime
	ready    *readyRecorder
	join     *P0MediaJoin
	cfg      P0MediaJoinConfig
	session  *domain.StreamSession
}

const (
	testTenant     = "tenant-1"
	testSession    = "session-1"
	testRuntimeID  = "rt-1"
	testGeneration = "gen-1"
	testDest       = "dest-1"
)

func newJoinHarness(t *testing.T, mutate ...func(*joinHarness)) *joinHarness {
	t.Helper()
	clock := &stepClock{now: time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)}
	h := &joinHarness{t: t, clock: clock, repo: newMemMediaRepo(clock), sessions: &lockedSessions{memoryRepo: newMemoryRepo()}}
	h.session = createRuntimeTestSession(t, h.sessions.memoryRepo, clock.Now(), domain.StatusPreparing)
	h.session.Platform = domain.MediaFacebookPlatform
	h.repo.p0[testTenant+"/"+testSession] = true
	h.repo.runtime[testTenant+"/"+testSession] = domain.RuntimeMediaInfo{
		RowID: testGeneration, Status: "active", RuntimeSessionID: testRuntimeID, LiveKitURL: "wss://livekit.test",
		Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": testGeneration,
			executioncontract.MerchantBindingKey: map[string]any{"generation": testGeneration, "runtime_session_id": testRuntimeID}},
	}
	h.lk = &fakeLK{host: "wss://livekit.test", egress: map[string]*lkproto.EgressInfo{},
		participants: map[string][]*lkproto.ParticipantInfo{testRuntimeID: {
			participant("runtime-data"), participant("lemonslice-avatar-agent", videoTrack("TR_v"), audioTrack("TR_a")),
		}}}
	h.egress = &fakeEgressStarter{lk: h.lk}
	h.platform = &fakePlatform{
		binding:      domain.MediaLiveBinding{State: domain.MediaPlatformBindingBound, DestinationID: testDest, ExternalSessionID: "live-1", BindingID: "bind-1"},
		health:       domain.MediaLiveHealth{StreamHealth: "good"},
		publishState: domain.MediaPlatformBindingPublished,
	}
	h.runtime = &fakeRuntime{view: domain.MediaExecutionView{
		Identity: domain.MediaIdentity{TenantID: testTenant, StreamSessionID: testSession, RuntimeSessionID: testRuntimeID, Generation: testGeneration},
		Phase:    "preparing",
	}}
	h.ready = &readyRecorder{repo: h.sessions}
	h.cfg = P0MediaJoinConfig{Enabled: true, LiveKitHost: "wss://livekit.test", MaxCleanupAttempts: 3}
	for _, m := range mutate {
		m(h)
	}
	h.rebuild()
	return h
}

func (h *joinHarness) rebuild() {
	h.join = NewP0MediaJoin(h.cfg, P0MediaJoinDeps{Repo: h.repo, LiveKit: h.lk, Egress: h.egress, Platform: h.platform,
		Runtime: h.runtime, Sessions: h.sessions, Ready: h.ready, Clock: h.clock, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func (h *joinHarness) tick() {
	h.t.Helper()
	if err := h.join.ProcessSession(context.Background(), testTenant, testSession); err != nil {
		h.t.Fatalf("ProcessSession: %v", err)
	}
}

// toReady drives a healthy harness through the preparing phase.
func (h *joinHarness) toReady() *domain.P0MediaSession {
	h.t.Helper()
	h.tick()
	row := h.repo.only(h.t)
	if row.State != domain.MediaStateReady {
		h.t.Fatalf("state = %s (blocker %q), want ready", row.State, row.LastErrorClass)
	}
	return row
}

func (h *joinHarness) setStatus(to domain.StreamStatus) {
	h.t.Helper()
	current := h.sessions.memoryRepo.sessions[testSession].Status
	if _, err := h.sessions.TransitionSession(context.Background(), testTenant, testSession, []domain.StreamStatus{current}, to, domain.StatusPatch{}); err != nil {
		h.t.Fatalf("transition to %s: %v", to, err)
	}
}

func errString(err error) string { return fmt.Sprint(err) }

var errBoom = errors.New("boom")
