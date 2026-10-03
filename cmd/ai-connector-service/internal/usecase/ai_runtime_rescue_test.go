package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// memoryCommandRepo is the durable C-RESCUE-CMD-001 record double.
type memoryCommandRepo struct {
	*memoryRuntimeControlRepo
	mu      sync.Mutex
	records map[string]*domain.AIRuntimeExecutionCommandRecord
}

func commandKey(id executioncontract.Identity, commandID string) string {
	return id.TenantID + "|" + id.BusinessSessionID + "|" + id.Generation + "|" + commandID
}

func (r *memoryCommandRepo) ClaimExecutionCommand(_ context.Context, req executioncontract.CommandRequest) (*domain.AIRuntimeExecutionCommandRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := commandKey(req.Identity, req.CommandID)
	if r.records[key] == nil {
		r.records[key] = &domain.AIRuntimeExecutionCommandRecord{Request: req}
	}
	copyRecord := *r.records[key]
	return &copyRecord, nil
}

func (r *memoryCommandRepo) RecordExecutionCommandOutcome(_ context.Context, outcome executioncontract.CommandOutcome, replayed bool) (*domain.AIRuntimeExecutionCommandRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record := r.records[commandKey(outcome.CommandRequest.Identity, outcome.CommandID)]
	if record.Outcome == nil {
		record.Outcome, record.RuntimeReplayed = &outcome, replayed
	}
	copyRecord := *record
	return &copyRecord, nil
}

func (r *memoryCommandRepo) MarkExecutionCommandReplayed(_ context.Context, id executioncontract.Identity, commandID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[commandKey(id, commandID)].ReplayCount++
	return nil
}

func (r *memoryCommandRepo) FindAppliedTerminalCommand(_ context.Context, id executioncontract.Identity) (*domain.AIRuntimeExecutionCommandRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, record := range r.records {
		if record.Request.Identity == id && record.Outcome != nil && record.Outcome.Status == "applied" &&
			(record.Request.Command == executioncontract.End || record.Request.Command == executioncontract.EmergencyEnd) {
			copyRecord := *record
			return &copyRecord, nil
		}
	}
	return nil, nil
}

// rescueRuntime applies commands the way the Runtime contract says, with a
// hot-meta replay by command_id.
type rescueRuntime struct {
	*DummyAIRuntime
	mu       sync.Mutex
	state    executioncontract.State
	caps     executioncontract.Capabilities
	calls    []executioncontract.CommandRequest
	outcomes map[string]executioncontract.CommandOutcome
	lose     int // responses lost after applying
	// rejectEndBeforeLive: end/emergency_end before the session is live is rejected durably, as
	// the Runtime does (invalid_lifecycle_state).
	rejectEndBeforeLive bool
	// rejectEndAlways: every end/emergency_end is a durable invalid_lifecycle_state rejection.
	rejectEndAlways bool
	interrupts      int
	getErr          error
}

func (p *rescueRuntime) GetExecution(context.Context, string) (executioncontract.State, executioncontract.Capabilities, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.getErr != nil {
		return executioncontract.State{}, executioncontract.Capabilities{}, p.getErr
	}
	return p.state, p.caps, nil
}

func (p *rescueRuntime) Interrupt(context.Context, string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.interrupts++
	return nil
}

func (p *rescueRuntime) RequestExecutionCommand(_ context.Context, _ string, req executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req)
	if prior, ok := p.outcomes[req.CommandID]; ok {
		if prior.CommandRequest != req {
			return executioncontract.CommandOutcome{}, false, &AIRuntimeHTTPError{StatusCode: 409, Detail: `{"code":"duplicate_command_conflict"}`}
		}
		return prior, true, nil
	}
	outcome := executioncontract.CommandOutcome{CommandRequest: req, ResultAt: time.Now().UTC(), AppliedEndReason: req.EndReason}
	if reason := executioncontract.ValidateCommand(p.state, req, p.caps); reason != "" {
		outcome.Status, outcome.ReasonCode = "rejected", reason
	} else if (req.Command == executioncontract.End || req.Command == executioncontract.EmergencyEnd) &&
		(p.rejectEndAlways || (p.rejectEndBeforeLive && (p.state.Phase == executioncontract.Ready || p.state.Phase == executioncontract.Preparing))) {
		outcome.Status, outcome.ReasonCode = "rejected", executioncontract.ReasonInvalidLifecycleState
	} else {
		held := false
		p.state.Sequence++
		outcome.Status, outcome.ReasonCode, outcome.Sequence = "applied", executioncontract.ReasonAppliedCommand, p.state.Sequence
		outcome.Effect, outcome.Held = executioncontract.RescueEffects[req.Command], &held
		switch req.Command {
		case executioncontract.Hold:
			held = true
		case executioncontract.End:
			p.state.Phase = executioncontract.Closing
		case executioncontract.EmergencyEnd:
			p.state.Phase = executioncontract.Ending
		}
	}
	p.outcomes[req.CommandID] = outcome
	if p.lose > 0 {
		p.lose--
		return executioncontract.CommandOutcome{}, false, context.DeadlineExceeded
	}
	return outcome, false, nil
}

func (p *rescueRuntime) setPhase(phase executioncontract.Phase) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state.Phase = phase
}

func (p *rescueRuntime) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

type recordingEnding struct {
	mu    sync.Mutex
	calls []StreamExecutionEndingNotification
}

func (n *recordingEnding) MarkExecutionEnding(_ context.Context, req StreamExecutionEndingNotification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, req)
	return nil
}

func (n *recordingEnding) snapshot() []StreamExecutionEndingNotification {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]StreamExecutionEndingNotification(nil), n.calls...)
}

var rescueCaps = []string{"command.hold", "command.resume", "command.interrupt", "command.end", "command.emergency_end"}

func rescueFixture(t *testing.T, available ...string) (*aiRuntimeControlUsecase, *rescueRuntime, *memoryCommandRepo, *recordingEnding, executioncontract.Identity) {
	t.Helper()
	id := executioncontract.Identity{TenantID: "tenant-1", BusinessSessionID: "business-1", RuntimeSessionID: "runtime-1", Generation: "generation-1"}
	repo := &memoryCommandRepo{memoryRuntimeControlRepo: &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID, RuntimeSessionID: id.RuntimeSessionID,
		Status: domain.AIRuntimeSessionStatusActive, CreatedAt: time.Now().UTC(),
		Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_rescue": true, "execution_generation": id.Generation},
	}}, records: map[string]*domain.AIRuntimeExecutionCommandRecord{}}
	repo.binding = &domain.AIRuntimeStreamBinding{TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID, Platform: "facebook"}
	runtime := &rescueRuntime{DummyAIRuntime: NewDummyAIRuntime(nil), outcomes: map[string]executioncontract.CommandOutcome{},
		caps:  executioncontract.Capabilities{Version: executioncontract.Version, Available: available},
		state: executioncontract.State{Identity: id, Phase: executioncontract.Selling, RuntimeReady: true, Sequence: 2},
	}
	ending := &recordingEnding{}
	control := NewAIRuntimeControlUsecase(repo, repo, runtime, AIRuntimeControlOptions{ExecutionEnding: ending}).(*aiRuntimeControlUsecase)
	return control, runtime, repo, ending, id
}

var requestedAt = time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)

func send(control *aiRuntimeControlUsecase, id executioncontract.Identity, commandID string, command executioncontract.Command, generation string) (executioncontract.CommandOutcome, bool, error) {
	return control.RequestExecutionCommand(context.Background(), id.TenantID, id.BusinessSessionID, "owner-1", commandID, command, requestedAt, generation)
}

func TestRescueHoldAppliedRecordedAndReplayedWithoutSecondRuntimeCall(t *testing.T) {
	control, runtime, repo, ending, id := rescueFixture(t, rescueCaps...)
	first, replayed, err := send(control, id, "hold-1", executioncontract.Hold, id.Generation)
	if err != nil || replayed || first.Status != "applied" || first.Effect != "held_at_safe_boundary" || first.Held == nil || !*first.Held {
		t.Fatalf("hold: %+v %v %v", first, replayed, err)
	}
	again, replayed, err := send(control, id, "hold-1", executioncontract.Hold, id.Generation)
	if err != nil || !replayed || again != first || runtime.callCount() != 1 {
		t.Fatalf("replay: %+v %v %v calls=%d", again, replayed, err, runtime.callCount())
	}
	if repo.records[commandKey(id, "hold-1")].ReplayCount != 1 || len(ending.snapshot()) != 0 {
		t.Fatal("replay not counted or Hold touched business state")
	}
}

func TestRescueDuplicateCommandIDWithDifferentIntentConflicts(t *testing.T) {
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	if _, _, err := send(control, id, "cmd-1", executioncontract.Hold, id.Generation); err != nil {
		t.Fatal(err)
	}
	if _, _, err := send(control, id, "cmd-1", executioncontract.EmergencyEnd, id.Generation); !errors.Is(err, domain.ErrExecutionCommandConflict) || runtime.callCount() != 1 {
		t.Fatalf("conflict: %v calls=%d", err, runtime.callCount())
	}
}

func TestRescueRuntimeConflictSurfacesAsConflict(t *testing.T) {
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	// The Runtime already bound the ID (e.g. API record lost); a new intent is refused.
	runtime.outcomes["cmd-1"] = executioncontract.CommandOutcome{CommandRequest: executioncontract.CommandRequest{Identity: id, CommandID: "cmd-1", Command: executioncontract.Hold}}
	if _, _, err := send(control, id, "cmd-1", executioncontract.Interrupt, id.Generation); !errors.Is(err, domain.ErrExecutionCommandConflict) {
		t.Fatalf("got %v", err)
	}
}

func TestRescueOversizedExpectedGenerationRejectedBeforeAnyRecord(t *testing.T) {
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	if _, _, err := send(control, id, "cmd-long", executioncontract.Hold, strings.Repeat("g", 129)); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("oversized expected_generation: %v", err)
	}
	if len(repo.records) != 0 || runtime.callCount() != 0 {
		t.Fatalf("oversized value must not create a record or reach the Runtime: %d %d", len(repo.records), runtime.callCount())
	}
}

func TestRescueStaleExpectedGenerationNeverReachesRuntime(t *testing.T) {
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	outcome, _, err := send(control, id, "old-1", executioncontract.EmergencyEnd, "generation-0")
	if err != nil || outcome.Status != "rejected" || outcome.ReasonCode != executioncontract.ReasonStaleGeneration || outcome.Generation != "generation-0" || runtime.callCount() != 0 {
		t.Fatalf("stale: %+v %v calls=%d", outcome, err, runtime.callCount())
	}
	stale := id
	stale.Generation = "generation-0"
	if repo.records[commandKey(stale, "old-1")].Outcome == nil {
		t.Fatal("stale rejection not audited")
	}
}

func TestRescueLostResponseRetryAppliesOnce(t *testing.T) {
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	runtime.lose = 1
	if _, _, err := send(control, id, "int-1", executioncontract.Interrupt, id.Generation); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost response: %v", err)
	}
	outcome, replayed, err := send(control, id, "int-1", executioncontract.Interrupt, id.Generation)
	if err != nil || !replayed || outcome.Status != "applied" || runtime.state.Sequence != 3 {
		t.Fatalf("retry: %+v %v %v seq=%d", outcome, replayed, err, runtime.state.Sequence)
	}
}

func TestRescueMissingCapabilityForwardedAndRecorded(t *testing.T) {
	control, _, repo, _, id := rescueFixture(t)
	outcome, _, err := send(control, id, "hold-1", executioncontract.Hold, id.Generation)
	if err != nil || outcome.Status != "rejected" || outcome.ReasonCode != executioncontract.ReasonUnsupportedCapability || repo.records[commandKey(id, "hold-1")].Outcome == nil {
		t.Fatalf("got %+v %v", outcome, err)
	}
}

func TestRescueRequiresDurableStoreAndPinnedGeneration(t *testing.T) {
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	if _, _, err := send(control, id, "hold-1", executioncontract.Hold, ""); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing expected_generation: %v", err)
	}
	if _, _, err := send(control, id, "x", executioncontract.Start, id.Generation); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("start through rescue path: %v", err)
	}
	noStore := NewAIRuntimeControlUsecase(control.sessions.(*memoryCommandRepo).memoryRuntimeControlRepo, nil, runtime, AIRuntimeControlOptions{}).(*aiRuntimeControlUsecase)
	if _, _, err := send(noStore, id, "hold-1", executioncontract.Hold, id.Generation); !errors.Is(err, domain.ErrAIRuntimeUnavailable) || runtime.callCount() != 0 {
		t.Fatalf("no durable record must fail closed: %v", err)
	}
}

func TestRescueEmergencyEndNotifiesEndingImmediately(t *testing.T) {
	control, _, _, ending, id := rescueFixture(t, rescueCaps...)
	outcome, _, err := send(control, id, "em-1", executioncontract.EmergencyEnd, id.Generation)
	calls := ending.snapshot()
	if err != nil || outcome.Effect != "ending_started" || len(calls) != 1 || calls[0].Reason != "merchant_emergency_end" || calls[0].Generation != id.Generation {
		t.Fatalf("emergency: %+v %v %+v", outcome, err, calls)
	}
}

func TestRescueEndNotifiesOnlyAfterRuntimeEnding(t *testing.T) {
	previous := endingWatchInterval
	endingWatchInterval = 5 * time.Millisecond
	defer func() { endingWatchInterval = previous }()
	control, runtime, _, ending, id := rescueFixture(t, rescueCaps...)
	outcome, _, err := send(control, id, "end-1", executioncontract.End, id.Generation)
	if err != nil || outcome.Effect != "closing_started" {
		t.Fatalf("end: %+v %v", outcome, err)
	}
	time.Sleep(30 * time.Millisecond)
	if len(ending.snapshot()) != 0 {
		t.Fatal("business ending before Runtime ENDING evidence")
	}
	runtime.setPhase(executioncontract.Ending)
	deadline := time.Now().Add(2 * time.Second)
	for len(ending.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	calls := ending.snapshot()
	if len(calls) != 1 || calls[0].Reason != "normal_end" {
		t.Fatalf("normal end notification: %+v", calls)
	}
}

func TestRescueGetExecutionReconcilesEndingForAppliedEnd(t *testing.T) {
	previous := endingWatchLimit
	endingWatchLimit = time.Millisecond // watcher gives up; reconcile must cover it
	defer func() { endingWatchLimit = previous }()
	control, runtime, _, ending, id := rescueFixture(t, rescueCaps...)
	if _, _, err := send(control, id, "end-1", executioncontract.End, id.Generation); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, _, err := control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID); err != nil || len(ending.snapshot()) != 0 {
		t.Fatalf("closing must not reconcile: %v", err)
	}
	runtime.setPhase(executioncontract.Ending)
	if _, _, err := control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if calls := ending.snapshot(); len(calls) != 1 || calls[0].Reason != "normal_end" {
		t.Fatalf("reconcile: %+v", calls)
	}
}

// F1: an unmarked session (switch was off at start) or a non-Facebook stream
// keeps the legacy interrupt/stop, and gets no rescue commands, even with the
// switch on now.
func TestRescueLegacyFacadeUnchangedWhenUnmarkedOrNotFacebook(t *testing.T) {
	for name, tc := range map[string]struct {
		marked   bool
		platform string
	}{"unmarked": {false, "facebook"}, "tiktok": {true, "tiktok"}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(executioncontract.RescueSwitchEnv, "1")
			control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
			repo.binding.Platform = tc.platform
			if !tc.marked {
				delete(repo.session.Metadata, "execution_rescue")
			}
			if err := control.Interrupt(context.Background(), id.TenantID, id.BusinessSessionID); err != nil || runtime.interrupts != 1 {
				t.Fatalf("legacy interrupt: %v", err)
			}
			for _, phase := range []executioncontract.Phase{executioncontract.Warming, executioncontract.Selling, executioncontract.Closing} {
				runtime.setPhase(phase)
				if err := control.GuardLegacyStop(context.Background(), id.TenantID, id.BusinessSessionID); err != nil {
					t.Fatalf("%s: legacy stop guarded: %v", phase, err)
				}
			}
			_, _, err := control.RequestExecutionCommand(context.Background(), id.TenantID, id.BusinessSessionID, "owner-1", "hold-1", executioncontract.Hold, time.Now(), id.Generation)
			if !errors.Is(err, domain.ErrAIRuntimeInvalidTransition) || len(repo.records) != 0 {
				t.Fatalf("rescue command must be refused with no record: %v records=%d", err, len(repo.records))
			}
		})
	}
}

func TestRescueLegacyInterruptAndStopOnP0UseExecutionCommand(t *testing.T) {
	t.Setenv(executioncontract.RescueSwitchEnv, "1")
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	if err := control.Interrupt(context.Background(), id.TenantID, id.BusinessSessionID); !errors.Is(err, domain.ErrUseExecutionCommand) || runtime.interrupts != 0 {
		t.Fatalf("P0 legacy interrupt: %v", err)
	}
	for phase, blocked := range map[executioncontract.Phase]bool{
		executioncontract.Warming: true, executioncontract.Selling: true, executioncontract.Closing: true,
		executioncontract.Preparing: false, executioncontract.Ready: false, executioncontract.Ending: false,
	} {
		runtime.setPhase(phase)
		if err := control.GuardLegacyStop(context.Background(), id.TenantID, id.BusinessSessionID); errors.Is(err, domain.ErrUseExecutionCommand) != blocked {
			t.Fatalf("%s: %v", phase, err)
		}
	}
	repo.session.Metadata = map[string]any{}
	if err := control.Interrupt(context.Background(), id.TenantID, id.BusinessSessionID); err != nil || runtime.interrupts != 1 {
		t.Fatalf("legacy interrupt: %v", err)
	}
	if err := control.GuardLegacyStop(context.Background(), id.TenantID, id.BusinessSessionID); err != nil {
		t.Fatalf("legacy stop guarded: %v", err)
	}
}

// Codex r3 F1: after start the per-session marker is the only gate; the
// process switch being off (or flipped off) must not un-guard a marked session.
func TestRescueMarkedSessionIgnoresLiveSwitchOff(t *testing.T) {
	t.Setenv(executioncontract.RescueSwitchEnv, "0")
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	if err := control.Interrupt(context.Background(), id.TenantID, id.BusinessSessionID); !errors.Is(err, domain.ErrUseExecutionCommand) || runtime.interrupts != 0 {
		t.Fatalf("marked interrupt with switch off: %v", err)
	}
	runtime.setPhase(executioncontract.Selling)
	if err := control.GuardLegacyStop(context.Background(), id.TenantID, id.BusinessSessionID); !errors.Is(err, domain.ErrUseExecutionCommand) {
		t.Fatalf("marked stop with switch off: %v", err)
	}
}

// R4-O5: an unreadable phase is refused only for a live/paused stream; an
// orphaned or pre-live one stays cleanable through the facade.
func TestRescueGuardLegacyStopWhenExecutionUnreadable(t *testing.T) {
	for status, blocked := range map[string]bool{"live": true, "paused": true, "ready": false, "ended": false} {
		control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
		repo.binding.StreamStatus = status
		runtime.getErr = errors.New("runtime gone")
		err := control.GuardLegacyStop(context.Background(), id.TenantID, id.BusinessSessionID)
		if errors.Is(err, domain.ErrUseExecutionCommand) != blocked || (!blocked && err != nil) {
			t.Fatalf("%s: err=%v want blocked=%v", status, err, blocked)
		}
	}
}

type recordingFailed struct {
	calls []StreamRuntimeFailedNotification
}

func (r *recordingFailed) MarkRuntimeFailed(_ context.Context, req StreamRuntimeFailedNotification) error {
	r.calls = append(r.calls, req)
	return nil
}

// Final-heads F1: ai-connector records API-held liveness evidence from its own
// Runtime reads so stream-service can tell a dead execution from an alive one.
func TestRescueGetExecutionRecordsLivenessEvidence(t *testing.T) {
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	failed := &recordingFailed{}
	control.executionFailed = failed
	now := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	control.clock = func() time.Time { return now }
	meta := func(key string) any { return repo.session.Metadata[key] }

	runtime.getErr = fmt.Errorf("%w: call AI runtime: refused", domain.ErrAIRuntimeUnavailable)
	_, _, _ = control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	first := meta(executioncontract.MetaUnreachableSince)
	if first != now.Format(time.RFC3339) {
		t.Fatalf("unreachable_since=%v", first)
	}
	control.clock = func() time.Time { return now.Add(time.Minute) }
	_, _, _ = control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	if meta(executioncontract.MetaUnreachableSince) != first {
		t.Fatal("first unreachable time must not move")
	}

	runtime.getErr = nil // reachable again clears it
	if _, _, err := control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if meta(executioncontract.MetaUnreachableSince) != "" || meta(executioncontract.MetaTerminalPhase) != nil {
		t.Fatalf("alive read left evidence: %v", repo.session.Metadata)
	}

	runtime.setPhase(executioncontract.Failed)
	for i := 0; i < 2; i++ {
		if _, _, err := control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID); err != nil {
			t.Fatal(err)
		}
	}
	if meta(executioncontract.MetaTerminalPhase) != "failed" || len(failed.calls) != 1 || failed.calls[0].Generation != id.Generation {
		t.Fatalf("terminal=%v notified=%+v", meta(executioncontract.MetaTerminalPhase), failed.calls)
	}
}

func TestRescueNotFoundIsUnreachableEvidenceAndUnmarkedRecordsNothing(t *testing.T) {
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	runtime.getErr = &AIRuntimeHTTPError{StatusCode: 404, Detail: "unknown session_id"}
	_, _, _ = control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	if repo.session.Metadata[executioncontract.MetaUnreachableSince] == nil {
		t.Fatal("404 not recorded as unreachable")
	}
	control, runtime, repo, _, id = rescueFixture(t, rescueCaps...)
	delete(repo.session.Metadata, "execution_rescue")
	runtime.getErr = fmt.Errorf("%w: down", domain.ErrAIRuntimeUnavailable)
	_, _, _ = control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	if repo.session.Metadata[executioncontract.MetaUnreachableSince] != nil {
		t.Fatal("unmarked session recorded evidence")
	}
}

type realExecRuntime struct {
	*rescueRuntime
	c *HTTPAIRuntimeClient
}

func (r realExecRuntime) GetExecution(ctx context.Context, id string) (executioncontract.State, executioncontract.Capabilities, error) {
	return r.c.GetExecution(ctx, id)
}

const healthyExecution = `{"state":{"tenant_id":"tenant-1","business_session_id":"business-1","runtime_session_id":"runtime-1","generation":"generation-1","phase":"selling"},"capabilities":{}}`

// Final-heads 2 R-A: a read the CALLER aborts against a healthy Runtime proves
// nothing and records no evidence.
func TestRescueCallerAbortedReadRecordsNoUnreachableEvidence(t *testing.T) {
	control, rt, repo, _, id := rescueFixture(t, rescueCaps...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(healthyExecution))
	}))
	defer srv.Close()
	control.provider = realExecRuntime{rt, NewHTTPAIRuntimeClient(srv.URL, "k", 5*time.Second, nil)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := control.GetExecution(ctx, id.TenantID, id.BusinessSessionID); err == nil {
		t.Fatal("expected the aborted read to fail")
	}
	if got := repo.session.Metadata[executioncontract.MetaUnreachableSince]; got != nil && got != "" {
		t.Fatalf("caller abort recorded evidence: %v", got)
	}
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	_, _, _ = control.GetExecution(cctx, id.TenantID, id.BusinessSessionID)
	if got := repo.session.Metadata[executioncontract.MetaUnreachableSince]; got != nil && got != "" {
		t.Fatalf("caller cancel recorded evidence: %v", got)
	}
}

// R-A: the end-time probe is a detached read: a cancelled caller context does
// not change its answer, and a genuinely dead Runtime is reported.
func TestRescueProbeExecutionIsDetachedAndClassifies(t *testing.T) {
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	probe := func() string {
		state, err := control.ProbeExecution(cancelled, id.TenantID, id.BusinessSessionID)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	if got := probe(); got != "alive" {
		t.Fatalf("healthy runtime, cancelled caller: %s", got)
	}
	runtime.getErr = &AIRuntimeHTTPError{StatusCode: 404, Detail: "gone"}
	if got := probe(); got != "unreachable" || repo.session.Metadata[executioncontract.MetaUnreachableGeneration] != id.Generation {
		t.Fatalf("404: %s %v", got, repo.session.Metadata)
	}
	runtime.getErr = &AIRuntimeHTTPError{StatusCode: 401, Detail: "no"}
	if got := probe(); got != "unknown" {
		t.Fatalf("401 must not count as unreachable: %s", got)
	}
	runtime.getErr = nil
	runtime.setPhase(executioncontract.Failed)
	if got := probe(); got != "dead" || repo.session.Metadata[executioncontract.MetaTerminalGeneration] != id.Generation {
		t.Fatalf("failed phase: %s %v", got, repo.session.Metadata)
	}
}

type flakyFailed struct {
	failures int
	calls    int
}

func (f *flakyFailed) MarkRuntimeFailed(context.Context, StreamRuntimeFailedNotification) error {
	f.calls++
	if f.calls <= f.failures {
		return errors.New("stream-service down")
	}
	return nil
}

// R-D: the failed-phase callback is retried on later reads until acknowledged,
// then not repeated.
func TestRescueFailedNotificationIsRetriedUntilAcknowledged(t *testing.T) {
	control, runtime, repo, _, id := rescueFixture(t, rescueCaps...)
	notifier := &flakyFailed{failures: 1}
	control.executionFailed = notifier
	runtime.setPhase(executioncontract.Failed)
	for i := 0; i < 4; i++ {
		if _, _, err := control.GetExecution(context.Background(), id.TenantID, id.BusinessSessionID); err != nil {
			t.Fatal(err)
		}
	}
	if notifier.calls != 2 || repo.session.Metadata[executioncontract.MetaFailedNotified] != id.Generation {
		t.Fatalf("calls=%d metadata=%v", notifier.calls, repo.session.Metadata)
	}
}

// Final-heads 3 F3-1/F3-2: a hung Runtime (no response within the probe timeout,
// read NOT cancelled by the caller) is unreachable and records evidence; a 503
// with a readable body is unknown and records none; a slow caller cancel records none.
func TestRescueProbeClassifiesHangAnd503(t *testing.T) {
	control, rt, repo, _, id := rescueFixture(t, rescueCaps...)
	control.probeTimeout = 100 * time.Millisecond
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer hang.Close()
	defer close(release)
	control.provider = realExecRuntime{rt, NewHTTPAIRuntimeClient(hang.URL, "k", 30*time.Second, nil)}
	start := time.Now()
	got, err := control.ProbeExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	if err != nil || got != "unreachable" || time.Since(start) > 3*time.Second {
		t.Fatalf("hang: %q %v after %s", got, err, time.Since(start))
	}
	if repo.session.Metadata[executioncontract.MetaUnreachableSince] == nil || repo.session.Metadata[executioncontract.MetaUnreachableGeneration] != id.Generation {
		t.Fatalf("hang evidence not recorded: %v", repo.session.Metadata)
	}

	control, rt, repo, _, id = rescueFixture(t, rescueCaps...)
	e503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"detail":"warming up"}`, http.StatusServiceUnavailable)
	}))
	defer e503.Close()
	control.provider = realExecRuntime{rt, NewHTTPAIRuntimeClient(e503.URL, "k", 5*time.Second, nil)}
	got, err = control.ProbeExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	if err != nil || got != "unknown" || repo.session.Metadata[executioncontract.MetaUnreachableSince] != nil {
		t.Fatalf("503: %q %v evidence=%v", got, err, repo.session.Metadata)
	}
}

// Final-heads 4: status classification. 404 and gateway failures (502/504) are
// unreachable; 503 and every other answer are unknown.
func TestExecutionUnreachableClassification(t *testing.T) {
	for status, want := range map[int]bool{404: true, 502: true, 504: true, 503: false, 500: false, 401: false, 409: false} {
		if got := executionUnreachable(&AIRuntimeHTTPError{StatusCode: status, Detail: "x"}); got != want {
			t.Fatalf("status %d: unreachable=%v want %v", status, got, want)
		}
	}
	if !executionUnreachable(fmt.Errorf("%w: refused", domain.ErrAIRuntimeUnavailable)) {
		t.Fatal("transport failure must be unreachable")
	}
}

func TestRescueProbeBehindProxyGatewayFailureIsUnreachable(t *testing.T) {
	for status, want := range map[int]string{502: "unreachable", 504: "unreachable", 503: "unknown"} {
		control, rt, repo, _, id := rescueFixture(t, rescueCaps...)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"detail":"upstream"}`, status)
		}))
		control.provider = realExecRuntime{rt, NewHTTPAIRuntimeClient(srv.URL, "k", 5*time.Second, nil)}
		got, err := control.ProbeExecution(context.Background(), id.TenantID, id.BusinessSessionID)
		srv.Close()
		recorded := repo.session.Metadata[executioncontract.MetaUnreachableSince] != nil
		if err != nil || got != want || recorded != (want == "unreachable") {
			t.Fatalf("%d: %q %v recorded=%v", status, got, err, recorded)
		}
	}
}

func (p *rescueRuntime) setStart(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.state.StartCommandID = id
}
