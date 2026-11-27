package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type memoryRuntimeControlRepo struct {
	binding *domain.AIRuntimeStreamBinding
	session *domain.AIRuntimeSession
	avatars map[string]*domain.AIRuntimeAvatar
	// script is the session_script_preparation row; nil = no row yet.
	script map[string]any
	// streamStatus is the business status GetStreamStatus reports; "" reads as draft, where script-first authoring starts.
	streamStatus    string
	streamStatusErr error
}

func (r *memoryRuntimeControlRepo) GetStreamStatus(context.Context, string, string) (string, error) {
	if r.streamStatusErr != nil {
		return "", r.streamStatusErr
	}
	if r.streamStatus == "" {
		return "draft", nil
	}
	return r.streamStatus, nil
}

var legacyScriptKeys = []string{"merchant_preparation", "merchant_generation", "merchant_generation_budget", "merchant_part_generation_budget"}

func (r *memoryRuntimeControlRepo) GetScriptPreparation(context.Context, string, string) (map[string]any, bool, error) {
	return r.script, r.script != nil, nil
}

func (r *memoryRuntimeControlRepo) MergeScriptPreparation(_ context.Context, _, _ string, patch map[string]any) error {
	if r.script == nil {
		r.script = map[string]any{}
	}
	for key, value := range patch {
		r.script[key] = value
	}
	return nil
}

// AdoptLegacyScriptPreparation mirrors the Postgres INSERT ... SELECT ... ON CONFLICT DO NOTHING.
func (r *memoryRuntimeControlRepo) AdoptLegacyScriptPreparation(context.Context, string, string) (bool, error) {
	if r.script != nil || r.session == nil {
		return false, nil
	}
	adopted := map[string]any{}
	for _, key := range legacyScriptKeys {
		if value, ok := r.session.Metadata[key]; ok {
			adopted[key] = value
		}
	}
	if len(adopted) == 0 {
		return false, nil
	}
	r.script = adopted
	return true, nil
}

func (r *memoryRuntimeControlRepo) GetStreamBinding(_ context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error) {
	if r.binding == nil || r.binding.TenantID != tenantID || r.binding.StreamSessionID != streamSessionID {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	copyBinding := *r.binding
	return &copyBinding, nil
}

func (r *memoryRuntimeControlRepo) ClaimRuntimeSession(_ context.Context, candidate *domain.AIRuntimeSession) (*domain.AIRuntimeSessionClaim, error) {
	if r.session == nil {
		copySession := *candidate
		copySession.ID = "mapping-1"
		copySession.CreatedAt = time.Now().UTC()
		copySession.UpdatedAt = copySession.CreatedAt
		r.session = &copySession
		return &domain.AIRuntimeSessionClaim{Session: r.session, Acquired: true}, nil
	}
	conflict := r.session.StreamSessionID != candidate.StreamSessionID ||
		r.session.IdempotencyKey != candidate.IdempotencyKey ||
		r.session.RequestHash != candidate.RequestHash
	return &domain.AIRuntimeSessionClaim{
		Session:   r.session,
		Duplicate: true,
		Conflict:  conflict,
	}, nil
}

func (r *memoryRuntimeControlRepo) CompleteRuntimeSessionStart(
	_ context.Context,
	_ string,
	_ string,
	completion domain.AIRuntimeSessionStartCompletion,
) (*domain.AIRuntimeSession, error) {
	if r.session == nil || r.session.Status != domain.AIRuntimeSessionStatusStarting {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	r.session.RuntimeSessionID = completion.RuntimeSessionID
	r.session.Mode = completion.Mode
	r.session.LiveKitURL = completion.LiveKitURL
	r.session.Status = domain.AIRuntimeSessionStatusActive
	r.session.StartedAt = &completion.StartedAt
	if completion.MetadataPatch != nil {
		if r.session.Metadata == nil {
			r.session.Metadata = map[string]any{}
		}
		for key, value := range completion.MetadataPatch {
			r.session.Metadata[key] = value
		}
		if members, ok := completion.MetadataPatch["runtime_members"].([]domain.AIRuntimeSessionMember); ok {
			r.session.RuntimeMembers = append([]domain.AIRuntimeSessionMember(nil), members...)
			delete(r.session.Metadata, "runtime_members")
		}
	}
	return r.session, nil
}

func (r *memoryRuntimeControlRepo) MarkRuntimeSessionStatus(
	_ context.Context,
	_ string,
	_ string,
	status string,
	lastError string,
	occurredAt time.Time,
) (*domain.AIRuntimeSession, error) {
	if r.session == nil {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	r.session.Status = status
	r.session.LastError = lastError
	r.session.UpdatedAt = occurredAt
	return r.session, nil
}

func (r *memoryRuntimeControlRepo) GetRuntimeSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	if r.session == nil {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	return r.session, nil
}

func (r *memoryRuntimeControlRepo) MergeRuntimeSessionMetadata(
	_ context.Context,
	_,
	_ string,
	patch map[string]any,
) (*domain.AIRuntimeSession, error) {
	if r.session == nil {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	if r.session.Metadata == nil {
		r.session.Metadata = map[string]any{}
	}
	for key, value := range patch {
		r.session.Metadata[key] = value
	}
	return r.session, nil
}

func (r *memoryRuntimeControlRepo) ListActiveRuntimeSessionsAfter(_ context.Context, afterID string, _ int) ([]*domain.AIRuntimeSession, error) {
	if afterID != "" || r.session == nil || r.session.Status != domain.AIRuntimeSessionStatusActive {
		return nil, nil
	}
	return []*domain.AIRuntimeSession{r.session}, nil
}

func (r *memoryRuntimeControlRepo) ListActiveRuntimeSessions(context.Context, int) ([]*domain.AIRuntimeSession, error) {
	if r.session != nil && r.session.Status == domain.AIRuntimeSessionStatusActive {
		return []*domain.AIRuntimeSession{r.session}, nil
	}
	return nil, nil
}

func (r *memoryRuntimeControlRepo) ResolveAISessionID(context.Context, string, string) (string, error) {
	if r.session == nil || r.session.Status != domain.AIRuntimeSessionStatusActive {
		return "", domain.ErrAIRuntimeSessionNotFound
	}
	return r.session.RuntimeSessionID, nil
}

func (r *memoryRuntimeControlRepo) ValidateAIHostBinding(context.Context, string, string, string) error {
	return nil
}

func (r *memoryRuntimeControlRepo) CreateRuntimeAvatar(context.Context, *domain.AIRuntimeAvatar) error {
	return nil
}

func (r *memoryRuntimeControlRepo) GetRuntimeAvatar(_ context.Context, _ string, avatarID string) (*domain.AIRuntimeAvatar, error) {
	for _, avatar := range r.avatars {
		if avatar.ID == avatarID {
			copyAvatar := *avatar
			return &copyAvatar, nil
		}
	}
	return nil, domain.ErrAIRuntimeAvatarNotFound
}

func (r *memoryRuntimeControlRepo) GetDefaultRuntimeAvatar(_ context.Context, _ string, aiHostID, _ string) (*domain.AIRuntimeAvatar, error) {
	if avatar := r.avatars[aiHostID]; avatar != nil {
		copyAvatar := *avatar
		return &copyAvatar, nil
	}
	return nil, domain.ErrAIRuntimeAvatarNotFound
}

func (r *memoryRuntimeControlRepo) ListRuntimeAvatars(context.Context, string, string) ([]*domain.AIRuntimeAvatar, error) {
	return nil, nil
}

func (r *memoryRuntimeControlRepo) UpdateRuntimeAvatar(context.Context, *domain.AIRuntimeAvatar) error {
	return nil
}

func (r *memoryRuntimeControlRepo) DeleteRuntimeAvatar(context.Context, string, string, time.Time) error {
	return nil
}

type trackingRuntimeProvider struct {
	*DummyAIRuntime
	// Tests inspect these fields after the provider calls finish.
	mu         sync.Mutex
	starts     int
	mediaMints int
	failAt     int
	stopped    []string
}

type p0RuntimeProvider struct {
	*trackingRuntimeProvider
	capabilities domain.AIRuntimeCapabilities
	identity     executioncontract.Identity
	rescue       bool
	runtimeOff   bool // the Runtime switch is off: it ignores the marker
	state        executioncontract.State
}

func (p *p0RuntimeProvider) Readiness(context.Context) (domain.AIRuntimeHealth, error) {
	return domain.AIRuntimeHealth{OK: true, Capabilities: p.capabilities}, nil
}

func (p *p0RuntimeProvider) StartRuntimeExecution(ctx context.Context, avatarID string, sandbox bool, identity executioncontract.Identity, rescue bool) (AIRuntimeProviderSessionStart, error) {
	p.identity, p.rescue = identity, rescue
	started, err := p.trackingRuntimeProvider.StartRuntimeSession(ctx, avatarID, sandbox)
	started.RescueCommands = rescue && !p.runtimeOff
	return started, err
}

func (p *p0RuntimeProvider) GetExecution(context.Context, string) (executioncontract.State, executioncontract.Capabilities, error) {
	return p.state, executioncontract.Capabilities{Version: executioncontract.Version}, nil
}

func (p *p0RuntimeProvider) RequestExecutionCommand(context.Context, string, executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	return executioncontract.CommandOutcome{}, false, nil
}

func TestP0StartCapabilityGateAndGeneration(t *testing.T) {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	provider := &p0RuntimeProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	req := domain.StartAIRuntimeSessionRequest{ExecutionContract: executioncontract.Version}
	if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", req); !errors.Is(err, domain.ErrAIRuntimeUnavailable) {
		t.Fatalf("missing capability must fail closed: %v", err)
	}
	if repo.session != nil || provider.starts != 0 {
		t.Fatal("incompatible runtime started")
	}
	provider.capabilities = domain.AIRuntimeCapabilities{Version: executioncontract.Version, Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"}}
	started, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", req)
	if err != nil {
		t.Fatal(err)
	}
	if provider.identity.Generation != started.Session.ID || provider.identity.BusinessSessionID != "stream-1" || started.Session.Metadata["execution_generation"] != started.Session.ID {
		t.Fatalf("execution identity mismatch: %+v", provider.identity)
	}
	provider.state = executioncontract.State{Identity: executioncontract.Identity{
		TenantID: "tenant-1", BusinessSessionID: "stream-1", RuntimeSessionID: started.Session.RuntimeSessionID, Generation: "old",
	}, Phase: executioncontract.Preparing}
	if _, _, err := control.(*aiRuntimeControlUsecase).GetExecution(context.Background(), "tenant-1", "stream-1"); !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) {
		t.Fatalf("stale generation read accepted: %v", err)
	}
	if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{}); !errors.Is(err, domain.ErrAIRuntimeIdempotency) {
		t.Fatalf("legacy/P0 idempotency collision: %v", err)
	}
}

// F1: the per-session rescue marker is set at start only for a Facebook P0
// session with the switch on, and is what Runtime and the API both honor.
func TestP0StartMarksRescueOnlyForFacebookWithSwitchOn(t *testing.T) {
	for name, tc := range map[string]struct {
		env, platform string
		want          bool
	}{"facebook on": {"1", "facebook", true}, "facebook off": {"", "facebook", false}, "tiktok on": {"1", "tiktok", false}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(executioncontract.RescueSwitchEnv, tc.env)
			repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
				TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing", Platform: tc.platform,
			}}
			provider := &p0RuntimeProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)},
				capabilities: domain.AIRuntimeCapabilities{Version: executioncontract.Version, Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"}}}
			control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
			started, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{ExecutionContract: executioncontract.Version})
			if err != nil {
				t.Fatal(err)
			}
			if provider.rescue != tc.want || started.Session.Metadata["execution_rescue"] != tc.want {
				t.Fatalf("rescue sent=%v metadata=%v want %v", provider.rescue, started.Session.Metadata["execution_rescue"], tc.want)
			}
		})
	}
}

func (p *trackingRuntimeProvider) StartRuntimeSession(context.Context, string, bool) (AIRuntimeProviderSessionStart, error) {
	p.mu.Lock()
	p.starts++
	start := p.starts
	p.mu.Unlock()

	if p.failAt > 0 && start == p.failAt {
		return AIRuntimeProviderSessionStart{}, errors.New("provider start failed")
	}
	sessionID := fmt.Sprintf("runtime-%d", start)
	return AIRuntimeProviderSessionStart{
		SessionID:          sessionID,
		LiveKitURL:         "ws://livekit.test",
		LiveKitClientToken: "initial-token-" + sessionID,
		Mode:               "SANDBOX",
	}, nil
}

func (p *trackingRuntimeProvider) MintMediaToken(_ context.Context, sessionID string) (domain.AIRuntimeMediaToken, error) {
	p.mu.Lock()
	p.mediaMints++
	p.mu.Unlock()
	return domain.AIRuntimeMediaToken{
		LiveKitURL: "ws://livekit.test",
		Token:      "fresh-token-" + sessionID,
		Room:       sessionID,
	}, nil
}

func (p *trackingRuntimeProvider) Stop(_ context.Context, sessionID string) error {
	p.mu.Lock()
	p.stopped = append(p.stopped, sessionID)
	p.mu.Unlock()
	return nil
}

func TestAIRuntimeStartIsIdempotentAndMintsFreshReplayToken(t *testing.T) {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID:        "tenant-1",
		StreamSessionID: "stream-1",
		AIHostID:        "host-1",
		AIHostConfigID:  "config-1",
		StreamStatus:    "preparing",
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	isSandbox := true
	request := domain.StartAIRuntimeSessionRequest{IsSandbox: &isSandbox}

	first, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "user-1", "event-1", request)
	if err != nil {
		t.Fatalf("first StartSession() error = %v", err)
	}
	if first.Replayed || first.LiveKitClientToken != "initial-token-runtime-1" {
		t.Fatalf("first response = %#v", first)
	}

	replay, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "user-1", "event-1", request)
	if err != nil {
		t.Fatalf("replayed StartSession() error = %v", err)
	}
	if !replay.Replayed || replay.LiveKitClientToken != "fresh-token-runtime-1" {
		t.Fatalf("replay response = %#v", replay)
	}
	if provider.starts != 1 || provider.mediaMints != 1 {
		t.Fatalf("provider side effects = starts:%d media:%d, want 1/1", provider.starts, provider.mediaMints)
	}
}

func TestAIRuntimeStartOrchestratesEveryCanonicalCastMember(t *testing.T) {
	repo := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
			Cast: []domain.AIRuntimeCastMember{
				{AIHostID: "host-2", AIHostConfigID: "config-2", Role: "cohost", Position: 1},
				{AIHostID: "host-1", AIHostConfigID: "config-1", Role: "primary", Position: 0},
				{AIHostID: "host-3", AIHostConfigID: "config-3", Role: "cohost", Position: 2},
			},
		},
		avatars: map[string]*domain.AIRuntimeAvatar{
			"host-1": {ID: "avatar-map-1", AIHostID: "host-1", RuntimeAvatarID: "provider-avatar-1", Status: domain.AIRuntimeAvatarStatusReady},
			"host-2": {ID: "avatar-map-2", AIHostID: "host-2", RuntimeAvatarID: "provider-avatar-2", Status: domain.AIRuntimeAvatarStatusReady},
			"host-3": {ID: "avatar-map-3", AIHostID: "host-3", RuntimeAvatarID: "provider-avatar-3", Status: domain.AIRuntimeAvatarStatusReady},
		},
	}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	result, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "user-1", "event-1", domain.StartAIRuntimeSessionRequest{})
	if err != nil {
		t.Fatalf("StartSession() error = %v", err)
	}
	if provider.starts != 3 || len(result.MediaSources) != 3 || len(result.Session.RuntimeMembers) != 3 {
		t.Fatalf("multi-KOL start = starts:%d sources:%d members:%d", provider.starts, len(result.MediaSources), len(result.Session.RuntimeMembers))
	}
	if !result.MediaSources[0].Primary || result.MediaSources[0].AIHostID != "host-1" || result.MediaSources[2].Position != 2 {
		t.Fatalf("media sources are not canonical: %#v", result.MediaSources)
	}
	if result.Session.RuntimeSessionID != "runtime-1" {
		t.Fatalf("primary projection runtime session = %q", result.Session.RuntimeSessionID)
	}
}

func TestAIRuntimeStartCompensatesPartiallyStartedCast(t *testing.T) {
	repo := &memoryRuntimeControlRepo{
		binding: &domain.AIRuntimeStreamBinding{
			TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
			Cast: []domain.AIRuntimeCastMember{
				{AIHostID: "host-1", AIHostConfigID: "config-1", Role: "primary", Position: 0},
				{AIHostID: "host-2", AIHostConfigID: "config-2", Role: "cohost", Position: 1},
			},
		},
		avatars: map[string]*domain.AIRuntimeAvatar{
			"host-1": {ID: "avatar-map-1", AIHostID: "host-1", RuntimeAvatarID: "provider-avatar-1", Status: domain.AIRuntimeAvatarStatusReady},
			"host-2": {ID: "avatar-map-2", AIHostID: "host-2", RuntimeAvatarID: "provider-avatar-2", Status: domain.AIRuntimeAvatarStatusReady},
		},
	}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil), failAt: 2}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "user-1", "event-1", domain.StartAIRuntimeSessionRequest{})
	if err == nil {
		t.Fatal("StartSession() error = nil, want provider failure")
	}
	if len(provider.stopped) != 1 || provider.stopped[0] != "runtime-1" {
		t.Fatalf("compensated sessions = %#v, want runtime-1", provider.stopped)
	}
	if repo.session == nil || repo.session.Status != domain.AIRuntimeSessionStatusFailed {
		t.Fatalf("logical session status = %#v", repo.session)
	}
}

func TestAIRuntimeStartRejectsIdempotencyPayloadChange(t *testing.T) {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID:        "tenant-1",
		StreamSessionID: "stream-1",
		AIHostID:        "host-1",
		AIHostConfigID:  "config-1",
		StreamStatus:    "preparing",
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	sandbox := true
	if _, err := control.StartSession(
		context.Background(),
		"tenant-1",
		"stream-1",
		"user-1",
		"event-1",
		domain.StartAIRuntimeSessionRequest{IsSandbox: &sandbox},
	); err != nil {
		t.Fatalf("first StartSession() error = %v", err)
	}

	sandbox = false
	_, err := control.StartSession(
		context.Background(),
		"tenant-1",
		"stream-1",
		"user-1",
		"event-1",
		domain.StartAIRuntimeSessionRequest{IsSandbox: &sandbox},
	)
	if !errors.Is(err, domain.ErrAIRuntimeIdempotency) {
		t.Fatalf("changed request error = %v, want idempotency conflict", err)
	}
	if provider.starts != 1 {
		t.Fatalf("provider starts = %d, want 1", provider.starts)
	}
}

func TestAIRuntimeStartEvaluatesScheduledDurationAgainstBudget(t *testing.T) {
	startAt := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	endAt := startAt.Add(90 * time.Minute)
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID:        "tenant-1",
		StreamSessionID: "stream-1",
		AIHostID:        "host-1",
		AIHostConfigID:  "config-1",
		StreamStatus:    "preparing",
		ScheduledStart:  startAt,
		ScheduledEnd:    &endAt,
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	budgetClient := &fakeBudgetClient{decision: domain.BudgetDecision{Action: domain.BudgetActionAllow}}
	guard := NewBudgetGuard(budgetClient, NewBudgetEstimator(DefaultBudgetCostRates()), false, nil)
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{BudgetGuard: guard})

	if _, err := control.StartSession(
		context.Background(),
		"tenant-1",
		"stream-1",
		"user-1",
		"event-1",
		domain.StartAIRuntimeSessionRequest{},
	); err != nil {
		t.Fatalf("StartSession() error = %v", err)
	}
	if budgetClient.evaluation.RequestID != "ai-runtime-session:mapping-1" {
		t.Fatalf("budget request id = %q", budgetClient.evaluation.RequestID)
	}
	if got := budgetClient.evaluation.Metadata["duration_seconds"]; got != int64(90*60) {
		t.Fatalf("duration_seconds = %#v, want 5400", got)
	}
}

func TestAIRuntimeBudgetDenialReleasesReservationBeforeReturning(t *testing.T) {
	for _, action := range []string{domain.BudgetActionDowngrade, domain.BudgetActionLock} {
		t.Run(action, func(t *testing.T) {
			repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
				TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
			}}
			provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
			client := &fakeBudgetClient{decision: domain.BudgetDecision{Action: action}}
			control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{BudgetGuard: NewBudgetGuard(client, nil, false, nil)})
			_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "user-1", "event-1", domain.StartAIRuntimeSessionRequest{})
			if !errors.Is(err, domain.ErrBudgetLocked) {
				t.Fatalf("err = %v", err)
			}
			if client.releases != 1 {
				t.Fatalf("releases = %d, want immediate release", client.releases)
			}
			if provider.starts != 0 {
				t.Fatalf("provider starts = %d", provider.starts)
			}
		})
	}
}

func TestRuntimeDefaultEstimateIsSynthetic432USDPerHour(t *testing.T) {
	estimate := NewBudgetEstimator(DefaultBudgetCostRates()).EstimateRuntimeSession(3600)
	if estimate.OriginalUSD() != "432.000500" || estimate.DowngradedUSD() != estimate.OriginalUSD() {
		t.Fatalf("estimate = %#v", estimate)
	}
}

func TestAIRuntimeUnknownBudgetOutcomeKeepsReservationForCachedAllowRetry(t *testing.T) {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	client := &fakeBudgetClient{err: context.DeadlineExceeded}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{BudgetGuard: NewBudgetGuard(client, nil, false, nil)})
	_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "user-1", "event-1", domain.StartAIRuntimeSessionRequest{})
	if !errors.Is(err, domain.ErrBudgetUnavailable) || client.releases != 0 || provider.starts != 0 {
		t.Fatalf("err=%v releases=%d starts=%d", err, client.releases, provider.starts)
	}
}

// R4-R2: API switch on + Runtime switch off => the Runtime does not accept the
// marker, the session is unmarked and the operator keeps legacy interrupt/stop.
func TestP0StartFollowsRuntimeAcceptedMarker(t *testing.T) {
	for name, runtimeOff := range map[string]bool{"api on runtime on": false, "api on runtime off": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(executioncontract.RescueSwitchEnv, "1")
			repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
				TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing", Platform: "facebook",
			}}
			provider := &p0RuntimeProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}, runtimeOff: runtimeOff,
				capabilities: domain.AIRuntimeCapabilities{Version: executioncontract.Version, Available: []string{"comment.p0.v1", "execution.evidence.v1", "execution.command_result.v1", "content.approved_speech.v1"}}}
			control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
			started, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{ExecutionContract: executioncontract.Version})
			if err != nil {
				t.Fatal(err)
			}
			if got := started.Session.Metadata["execution_rescue"]; got != !runtimeOff {
				t.Fatalf("execution_rescue=%v runtimeOff=%v", got, runtimeOff)
			}
			err = control.Interrupt(context.Background(), "tenant-1", "stream-1")
			if runtimeOff == errors.Is(err, domain.ErrUseExecutionCommand) {
				t.Fatalf("interrupt err=%v runtimeOff=%v", err, runtimeOff)
			}
		})
	}
}

// R4-R3: without the Runtime admin key the API never asks the Runtime to mark.
func TestHTTPAIRuntimeClientDoesNotRequestRescueWithoutAdminKey(t *testing.T) {
	for adminKey, want := range map[string]bool{"": false, "admin-secret": true} {
		var got any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			got = body["rescue_commands"]
			_, _ = w.Write([]byte(`{"session_id":"runtime-1","rescue_commands":true}`))
		}))
		client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL + "/api/v1/", ViewerKey: "v", AdminKey: adminKey, Timeout: time.Second})
		if _, err := client.StartRuntimeExecution(context.Background(), "", true, executioncontract.Identity{TenantID: "t", BusinessSessionID: "b", Generation: "g"}, true); err != nil {
			t.Fatal(err)
		}
		server.Close()
		if got != want {
			t.Fatalf("admin key %q: rescue_commands=%v want %v", adminKey, got, want)
		}
	}
}
