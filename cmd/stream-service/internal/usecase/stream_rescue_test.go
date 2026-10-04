package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-016 business coupling: Hold is not business pause, and End /
// Emergency End reach ending (never failed) only on Runtime evidence.
func newRescueUsecase(t *testing.T, readiness domain.RuntimeReadiness, status domain.StreamStatus) (*gatedRepo, *recordingPublisher, *recordingEngine, domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	return newRescueUsecaseOpts(t, readiness, status, Options{})
}

func newRescueUsecaseOpts(t *testing.T, readiness domain.RuntimeReadiness, status domain.StreamStatus, opts Options) (*gatedRepo, *recordingPublisher, *recordingEngine, domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: readiness}
	publisher, engine := &recordingPublisher{}, &recordingEngine{}
	opts.Clock = fixedClock{now: now}
	uc := NewStreamUsecase(repo, publisher, engine, opts)
	session := mustCreateSession(t, uc, now)
	repo.sessions[session.ID].Status = status
	publisher.events = nil
	return repo, publisher, engine, uc, repo.sessions[session.ID]
}

func lastEvent(p *recordingPublisher) string {
	if len(p.events) == 0 {
		return ""
	}
	return p.events[len(p.events)-1].EventType
}

func TestEndFromExecutionMovesP0LiveToEndingOnCurrentGeneration(t *testing.T) {
	for _, reason := range []string{"normal_end", "merchant_emergency_end"} {
		for _, from := range []domain.StreamStatus{domain.StatusLive, domain.StatusPaused} {
			_, publisher, _, uc, session := newRescueUsecase(t, rescueReadiness(), from)
			ended, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: reason})
			if err != nil || ended.Status != domain.StatusEnding || lastEvent(publisher) != domain.EventSessionStopRequested {
				t.Fatalf("%s from %s: %+v %v %s", reason, from, ended, err, lastEvent(publisher))
			}
		}
	}
}

func TestEndFromExecutionRejectsStaleLegacyAndUnknownReason(t *testing.T) {
	cases := map[string]struct {
		readiness domain.RuntimeReadiness
		callback  domain.RuntimeCallback
		want      error
	}{
		"stale generation": {rescueReadiness(), domain.RuntimeCallback{Generation: "gen-0", Reason: "normal_end"}, domain.ErrStaleRuntimeGeneration},
		"no generation":    {rescueReadiness(), domain.RuntimeCallback{Reason: "normal_end"}, domain.ErrStaleRuntimeGeneration},
		"legacy":           {domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.RuntimeCallback{Generation: "gen-1", Reason: "normal_end"}, domain.ErrInvalidStatusTransition},
		"unknown reason":   {rescueReadiness(), domain.RuntimeCallback{Generation: "gen-1", Reason: "execution_failed"}, domain.ErrValidation},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo, publisher, _, uc, session := newRescueUsecase(t, tc.readiness, domain.StatusLive)
			_, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, tc.callback)
			if !errors.Is(err, tc.want) || repo.sessions[session.ID].Status != domain.StatusLive || len(publisher.events) != 0 {
				t.Fatalf("err=%v status=%s events=%d", err, repo.sessions[session.ID].Status, len(publisher.events))
			}
		})
	}
}

func TestEndFromExecutionAlreadyEndingIsNotAReplayedTransition(t *testing.T) {
	_, publisher, _, uc, session := newRescueUsecase(t, rescueReadiness(), domain.StatusEnding)
	if _, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: "normal_end"}); !errors.Is(err, domain.ErrInvalidStatusTransition) || len(publisher.events) != 0 {
		t.Fatalf("second ending must not republish: %v", err)
	}
}

// rescueReadiness is a Facebook P0 stream whose Runtime session was marked
// rescue-enabled at start (the one per-session gate).
func rescueReadiness() domain.RuntimeReadiness {
	r := facebookReadiness()
	r.RuntimeMetadata["execution_rescue"] = true
	return r
}

// F1: an unmarked session (switch was off at start) or a non-Facebook stream
// keeps pause and emergency stop exactly as legacy, even when P0-classified.
func TestP0RescueRoutingUnmarkedOrTikTokKeepsLegacyPauseAndEmergencyStop(t *testing.T) {
	tiktok := rescueReadiness()
	tiktok.Platform = "tiktok"
	for name, readiness := range map[string]domain.RuntimeReadiness{"unmarked facebook": facebookReadiness(), "tiktok": tiktok} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LIVENTO_P0_RESCUE_COMMANDS", "1") // the live switch must not matter
			_, _, _, uc, session := newRescueUsecase(t, readiness, domain.StatusLive)
			if paused, err := uc.PauseSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); err != nil || paused.Status != domain.StatusPaused {
				t.Fatalf("pause: %+v %v", paused, err)
			}
			_, _, engine, uc, session := newRescueUsecase(t, readiness, domain.StatusLive)
			failed, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", domain.EmergencyStopSessionRequest{Reason: "x"})
			if err != nil || failed.Status != domain.StatusFailed || len(engine.terminated) != 1 {
				t.Fatalf("emergency: %+v %v", failed, err)
			}
		})
	}
}

func TestP0BusinessPauseRejectedLegacyPauseUnchanged(t *testing.T) {
	repo, publisher, _, uc, session := newRescueUsecase(t, rescueReadiness(), domain.StatusLive)
	if _, err := uc.PauseSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, ErrBusinessPauseUnavailable) {
		t.Fatalf("P0 pause: %v", err)
	}
	if repo.sessions[session.ID].Status != domain.StatusLive || len(publisher.events) != 0 {
		t.Fatal("P0 pause changed business state")
	}
	_, _, _, uc, session = newRescueUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.StatusLive)
	paused, err := uc.PauseSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{})
	if err != nil || paused.Status != domain.StatusPaused {
		t.Fatalf("legacy pause: %+v %v", paused, err)
	}
}

// F2: the untracked business emergency-stop is refused for a live rescue P0
// session (fail closed); a pre-live one has nothing to hard-cancel and ends.
func TestP0EmergencyStopRefusedWhenLiveEndsWhenPreLiveLegacyStillFails(t *testing.T) {
	req := domain.EmergencyStopSessionRequest{Reason: "operator emergency"}
	for _, from := range []domain.StreamStatus{domain.StatusLive, domain.StatusPaused} {
		repo, publisher, engine, uc, session := newRescueUsecase(t, rescueReadiness(), from)
		_, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
		if !errors.Is(err, ErrEmergencyStopUseCommand) || repo.sessions[session.ID].Status != from || len(publisher.events) != 0 || len(engine.terminated) != 0 {
			t.Fatalf("%s: %v status=%s events=%d", from, err, repo.sessions[session.ID].Status, len(publisher.events))
		}
	}
	_, publisher, _, uc, session := newRescueUsecase(t, rescueReadiness(), domain.StatusReady)
	stopped, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil || stopped.Status != domain.StatusEnding || stopped.FailureReason != "" || lastEvent(publisher) != domain.EventSessionStopRequested {
		t.Fatalf("P0 pre-live emergency: %+v %v", stopped, err)
	}
	again, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil || again.Status != domain.StatusEnding {
		t.Fatalf("P0 emergency retry: %+v %v", again, err)
	}
	_, _, engine, uc, session := newRescueUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, domain.StatusLive)
	failed, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner-1", req)
	if err != nil || failed.Status != domain.StatusFailed || len(engine.terminated) != 1 {
		t.Fatalf("legacy emergency: %+v %v", failed, err)
	}
}

// R4-R1: owner/admin stop, complete and fail do not end a live rescue P0 stream
// without an execution command; pre-live and legacy behaviour is unchanged.
func TestP0BusinessStopCompleteFailRefusedWhenLiveAllowedOtherwise(t *testing.T) {
	ops := map[string]func(uc domain.StreamUsecase, s *domain.StreamSession) (*domain.StreamSession, error){
		"stop": func(uc domain.StreamUsecase, s *domain.StreamSession) (*domain.StreamSession, error) {
			return uc.RequestStopSession(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{})
		},
		"complete": func(uc domain.StreamUsecase, s *domain.StreamSession) (*domain.StreamSession, error) {
			return uc.CompleteSession(context.Background(), s.TenantID, s.ID, "owner-1", domain.TransitionRequest{})
		},
		"fail": func(uc domain.StreamUsecase, s *domain.StreamSession) (*domain.StreamSession, error) {
			return uc.FailSession(context.Background(), s.TenantID, s.ID, "owner-1", domain.FailSessionRequest{Reason: "operator"})
		},
	}
	for name, op := range ops {
		for _, from := range []domain.StreamStatus{domain.StatusLive, domain.StatusPaused} {
			repo, publisher, _, uc, session := newRescueUsecase(t, rescueReadiness(), from)
			if _, err := op(uc, session); !errors.Is(err, ErrBusinessEndUseCommand) || repo.sessions[session.ID].Status != from || len(publisher.events) != 0 {
				t.Fatalf("%s from %s: %v status=%s", name, from, err, repo.sessions[session.ID].Status)
			}
			_, _, _, legacy, lsession := newRescueUsecase(t, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, from)
			if got, err := op(legacy, lsession); err != nil || got == nil {
				t.Fatalf("legacy %s from %s: %v", name, from, err)
			}
		}
	}
	// Pre-live P0 stop is unchanged.
	_, _, _, uc, session := newRescueUsecase(t, rescueReadiness(), domain.StatusReady)
	if got, err := ops["stop"](uc, session); err != nil || got.Status != domain.StatusEnding {
		t.Fatalf("pre-live stop: %+v %v", got, err)
	}
	// The system-originated end from Runtime evidence still works on a live P0 stream.
	_, _, _, uc, session = newRescueUsecase(t, rescueReadiness(), domain.StatusLive)
	if _, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: "normal_end"}); errors.Is(err, ErrBusinessEndUseCommand) {
		t.Fatalf("system end refused: %v", err)
	}
}

type fakeProber struct {
	state string
	err   error
	calls int
}

func (f *fakeProber) ProbeExecution(context.Context, string, string) (string, error) {
	f.calls++
	return f.state, f.err
}

func ownerEnds() map[string]func(domain.StreamUsecase, *domain.StreamSession) error {
	return map[string]func(domain.StreamUsecase, *domain.StreamSession) error{
		"stop": func(uc domain.StreamUsecase, s *domain.StreamSession) error {
			_, err := uc.RequestStopSession(context.Background(), s.TenantID, s.ID, "owner", domain.TransitionRequest{})
			return err
		},
		"complete": func(uc domain.StreamUsecase, s *domain.StreamSession) error {
			_, err := uc.CompleteSession(context.Background(), s.TenantID, s.ID, "owner", domain.TransitionRequest{})
			return err
		},
		"fail": func(uc domain.StreamUsecase, s *domain.StreamSession) error {
			_, err := uc.FailSession(context.Background(), s.TenantID, s.ID, "owner", domain.FailSessionRequest{Reason: "operator"})
			return err
		},
	}
}

func newProbedUsecase(t *testing.T, readiness domain.RuntimeReadiness, prober domain.ExecutionProber) (domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: readiness}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, &recordingEngine{}, Options{Clock: fixedClock{now: now}, ExecutionProber: prober})
	session := mustCreateSession(t, uc, now)
	repo.sessions[session.ID].Status = domain.StatusLive
	repo.sessions[session.ID].ScheduledEndAt = nil // no scheduler escape: must not be stuck
	return uc, repo.sessions[session.ID]
}

// Final-heads F1 / review 2: owner routes are closed while the execution is
// alive; row/terminal evidence (current generation) opens them without a probe;
// stored unreachable evidence is never trusted alone and needs an end-time probe.
func TestP0BusinessEndLivenessByEvidence(t *testing.T) {
	at := func(d time.Duration) string {
		return time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC).Add(-d).Format(time.RFC3339)
	}
	unreachable := func(r *domain.RuntimeReadiness, since, gen string) {
		r.RuntimeMetadata[executioncontract.MetaUnreachableSince] = since
		r.RuntimeMetadata[executioncontract.MetaUnreachableGeneration] = gen
	}
	terminal := func(r *domain.RuntimeReadiness, phase, gen string) {
		r.RuntimeMetadata[executioncontract.MetaTerminalPhase] = phase
		r.RuntimeMetadata[executioncontract.MetaTerminalGeneration] = gen
	}
	cases := map[string]struct {
		mutate func(*domain.RuntimeReadiness)
		probe  string
		dead   bool
		probes int
	}{
		"alive":                            {func(r *domain.RuntimeReadiness) {}, "", false, 1},
		"row stopped (repro)":              {func(r *domain.RuntimeReadiness) { r.RuntimeStatus = "stopped" }, "", true, 0},
		"row failed":                       {func(r *domain.RuntimeReadiness) { r.RuntimeStatus = "failed" }, "", true, 0},
		"terminal failed current gen":      {func(r *domain.RuntimeReadiness) { terminal(r, "failed", "gen-1") }, "", true, 0},
		"terminal ended current gen":       {func(r *domain.RuntimeReadiness) { terminal(r, "ended", "gen-1") }, "", true, 0},
		"terminal other generation":        {func(r *domain.RuntimeReadiness) { terminal(r, "failed", "gen-0") }, "", false, 1},
		"terminal without generation":      {func(r *domain.RuntimeReadiness) { terminal(r, "failed", "") }, "", false, 1},
		"unreachable inside grace":         {func(r *domain.RuntimeReadiness) { unreachable(r, at(30*time.Second), "gen-1") }, "", false, 0},
		"stale unreachable, probe dead":    {func(r *domain.RuntimeReadiness) { unreachable(r, at(3*time.Minute), "gen-1") }, "unreachable", true, 1},
		"stale unreachable, healthy":       {func(r *domain.RuntimeReadiness) { unreachable(r, at(3*time.Minute), "gen-1") }, "alive", false, 1},
		"stale unreachable, probe unknown": {func(r *domain.RuntimeReadiness) { unreachable(r, at(3*time.Minute), "gen-1") }, "unknown", false, 1},
		"stale unreachable, other gen":     {func(r *domain.RuntimeReadiness) { unreachable(r, at(3*time.Minute), "gen-0") }, "unreachable", false, 1},
		"unreachable in the future":        {func(r *domain.RuntimeReadiness) { unreachable(r, at(-time.Hour), "gen-1") }, "unreachable", false, 0},
		"very old unreachable, healthy":    {func(r *domain.RuntimeReadiness) { unreachable(r, at(30*24*time.Hour), "gen-1") }, "alive", false, 1},
		"unparseable":                      {func(r *domain.RuntimeReadiness) { unreachable(r, "garbage", "gen-1") }, "unreachable", false, 0},
		"cleared":                          {func(r *domain.RuntimeReadiness) { unreachable(r, "", "") }, "unreachable", false, 1},
	}
	for name, tc := range cases {
		for op, run := range ownerEnds() {
			readiness := rescueReadiness()
			tc.mutate(&readiness)
			prober := &fakeProber{state: tc.probe}
			uc, session := newProbedUsecase(t, readiness, prober)
			err := run(uc, session)
			if tc.dead && err != nil || !tc.dead && !errors.Is(err, ErrBusinessEndUseCommand) || prober.calls != tc.probes {
				t.Fatalf("%s/%s: err=%v dead=%v probes=%d want %d", name, op, err, tc.dead, prober.calls, tc.probes)
			}
		}
	}
}

// A missing or failing prober fails closed (never opens the route).
func TestP0BusinessEndStaleEvidenceFailsClosedWithoutUsableProbe(t *testing.T) {
	readiness := rescueReadiness()
	readiness.RuntimeMetadata[executioncontract.MetaUnreachableSince] = time.Date(2026, 9, 30, 9, 50, 0, 0, time.UTC).Format(time.RFC3339)
	readiness.RuntimeMetadata[executioncontract.MetaUnreachableGeneration] = "gen-1"
	for name, prober := range map[string]domain.ExecutionProber{"nil": nil, "error": &fakeProber{err: errors.New("down")}} {
		uc, session := newProbedUsecase(t, readiness, prober)
		if err := ownerEnds()["stop"](uc, session); !errors.Is(err, ErrBusinessEndUseCommand) {
			t.Fatalf("%s prober: %v", name, err)
		}
	}
}

func TestP0EmergencyStopAllowedWhenExecutionDead(t *testing.T) {
	readiness := rescueReadiness()
	readiness.RuntimeStatus = "stopped"
	uc, session := newProbedUsecase(t, readiness, nil)
	got, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "owner", domain.EmergencyStopSessionRequest{Reason: "runtime dead"})
	if err != nil || got.Status != domain.StatusFailed {
		t.Fatalf("dead emergency stop: %+v %v", got, err)
	}
}

// The system-originated path: ai-connector reports a dead execution and the
// stream is failed through FailFromRuntime; an alive one is still refused.
func TestFailFromRuntimeEndsMarkedLiveStreamOnlyWhenExecutionDead(t *testing.T) {
	cb := domain.RuntimeCallback{Generation: "gen-1", Reason: "execution_failed"}
	alive := rescueReadiness()
	_, _, _, uc, session := newRescueUsecase(t, alive, domain.StatusLive)
	if _, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, cb); err == nil {
		t.Fatal("alive marked live stream failed by callback")
	}
	dead := rescueReadiness()
	dead.RuntimeMetadata[executioncontract.MetaTerminalPhase] = "failed"
	dead.RuntimeMetadata[executioncontract.MetaTerminalGeneration] = "gen-1"
	for _, from := range []domain.StreamStatus{domain.StatusLive, domain.StatusPaused} {
		_, _, _, uc, session = newRescueUsecase(t, dead, from)
		if got, err := uc.FailFromRuntime(context.Background(), session.TenantID, session.ID, cb); err != nil || got.Status != domain.StatusFailed {
			t.Fatalf("%s: %+v %v", from, got, err)
		}
	}
}

type slowProber struct {
	delay time.Duration
	state string
}

func (p slowProber) ProbeExecution(ctx context.Context, _, _ string) (string, error) {
	select {
	case <-time.After(p.delay):
		return p.state, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func newTimedUsecase(t *testing.T, readiness domain.RuntimeReadiness, prober domain.ExecutionProber, timeout time.Duration) (domain.StreamUsecase, *domain.StreamSession) {
	t.Helper()
	now := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: readiness}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, &recordingEngine{}, Options{Clock: fixedClock{now: now}, ExecutionProber: prober, ExecutionProbeTimeout: timeout})
	session := mustCreateSession(t, uc, now)
	repo.sessions[session.ID].Status = domain.StatusLive
	return uc, repo.sessions[session.ID]
}

// Final-heads 3 F3-1: the probe timeout hierarchy. A probe answer that arrives
// inside stream-service's timeout is used; a probe that does not complete fails
// closed. Stale unreachable evidence + a slow-but-timely "unreachable" opens.
func TestP0BusinessEndProbeTimeoutHierarchy(t *testing.T) {
	stale := rescueReadiness()
	stale.RuntimeMetadata[executioncontract.MetaUnreachableSince] = time.Date(2026, 9, 30, 9, 50, 0, 0, time.UTC).Format(time.RFC3339)
	stale.RuntimeMetadata[executioncontract.MetaUnreachableGeneration] = "gen-1"
	uc, session := newTimedUsecase(t, stale, slowProber{delay: 80 * time.Millisecond, state: "unreachable"}, 2*time.Second)
	if err := ownerEnds()["stop"](uc, session); err != nil {
		t.Fatalf("timely unreachable probe must open the route: %v", err)
	}
	uc, session = newTimedUsecase(t, stale, slowProber{delay: 5 * time.Second, state: "unreachable"}, 100*time.Millisecond)
	start := time.Now()
	if err := ownerEnds()["stop"](uc, session); !errors.Is(err, ErrBusinessEndUseCommand) {
		t.Fatalf("hung probe must fail closed: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("probe not bounded by its timeout: %s", time.Since(start))
	}
}

// F3-1: with no stored evidence for a live marked stream, the first end attempt
// runs exactly one recording probe and stays closed; it does not refuse blindly.
func TestP0BusinessEndNoEvidenceRunsOneRecordingProbe(t *testing.T) {
	prober := &fakeProber{state: "unreachable"}
	uc, session := newProbedUsecase(t, rescueReadiness(), prober)
	if err := ownerEnds()["stop"](uc, session); !errors.Is(err, ErrBusinessEndUseCommand) || prober.calls != 1 {
		t.Fatalf("err=%v probes=%d", err, prober.calls)
	}
	// A probe that observed a terminal phase opens it immediately.
	dead := &fakeProber{state: "dead"}
	uc, session = newProbedUsecase(t, rescueReadiness(), dead)
	if err := ownerEnds()["stop"](uc, session); err != nil || dead.calls != 1 {
		t.Fatalf("dead probe: err=%v probes=%d", err, dead.calls)
	}
}

// Non-rescue P0 (unmarked Facebook, TikTok) must never be moved to ending by
// an execution-ending callback.
func TestEndFromExecutionRequiresRescueP0(t *testing.T) {
	tiktok := rescueReadiness()
	tiktok.Platform = "tiktok"
	for name, readiness := range map[string]domain.RuntimeReadiness{"unmarked facebook": facebookReadiness(), "tiktok": tiktok} {
		t.Run(name, func(t *testing.T) {
			repo, publisher, _, uc, session := newRescueUsecase(t, readiness, domain.StatusLive)
			_, err := uc.EndFromExecution(context.Background(), session.TenantID, session.ID, domain.RuntimeCallback{Generation: "gen-1", Reason: "normal_end"})
			if !errors.Is(err, domain.ErrInvalidStatusTransition) || repo.sessions[session.ID].Status != domain.StatusLive || len(publisher.events) != 0 {
				t.Fatalf("err=%v status=%s", err, repo.sessions[session.ID].Status)
			}
		})
	}
}
