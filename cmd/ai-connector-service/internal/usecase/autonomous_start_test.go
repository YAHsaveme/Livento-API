package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type autonomousProvider struct {
	*DummyAIRuntime
	mu                sync.Mutex
	state             executioncontract.State
	caps              executioncontract.Capabilities
	calls             []executioncontract.CommandRequest
	outcome           *executioncontract.CommandOutcome
	ambiguous         bool
	rejected          bool
	badReceipt        bool
	dependencyFailure bool
}

func (p *autonomousProvider) Readiness(context.Context) (domain.AIRuntimeHealth, error) {
	return domain.AIRuntimeHealth{OK: !p.dependencyFailure}, nil
}

func (p *autonomousProvider) GetExecution(context.Context, string) (executioncontract.State, executioncontract.Capabilities, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, p.caps, nil
}

func (p *autonomousProvider) RequestExecutionCommand(_ context.Context, _ string, req executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req)
	replayed := p.outcome != nil
	if p.outcome == nil {
		p.outcome = &executioncontract.CommandOutcome{CommandRequest: req, Status: "applied", ReasonCode: "opening_scheduled", ResultAt: time.Now().UTC(), OpeningTurnID: req.CommandID + ":opening"}
		p.state.StartCommandID = req.CommandID
		if p.rejected {
			p.outcome.Status = "rejected"
			p.outcome.ReasonCode = "stale_binding"
			p.outcome.OpeningTurnID = ""
		}
	}
	if p.ambiguous {
		p.ambiguous = false
		return executioncontract.CommandOutcome{}, false, context.DeadlineExceeded
	}
	result := *p.outcome
	if p.badReceipt {
		result.Generation = "other"
	}
	return result, replayed, nil
}

func autonomousFixture() (*aiRuntimeControlUsecase, *autonomousProvider, executioncontract.Identity) {
	id := executioncontract.Identity{TenantID: "tenant-1", BusinessSessionID: "business-1", RuntimeSessionID: "runtime-1", Generation: "generation-1"}
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{
		TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID, RuntimeSessionID: id.RuntimeSessionID,
		Status: domain.AIRuntimeSessionStatusActive, CreatedAt: time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC),
		Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": id.Generation},
	}}
	provider := &autonomousProvider{DummyAIRuntime: NewDummyAIRuntime(nil),
		caps: executioncontract.Capabilities{Version: executioncontract.Version, Available: []string{"command.start", "content.approved_speech.v1"}},
		state: executioncontract.State{Identity: id, Phase: executioncontract.Ready, RuntimeReady: true, ApprovedEnvelopeHash: "approved",
			MediaReadiness: &executioncontract.MediaReadiness{ReadinessID: "fixture-ready-1", DestinationID: "fixture-destination", SourceID: "fixture-source", MediaReady: true, PlatformReady: true}},
	}
	return NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{}).(*aiRuntimeControlUsecase), provider, id
}

func TestAutonomousStartAmbiguousResponseAndConcurrentRetries(t *testing.T) {
	control, provider, id := autonomousFixture()
	provider.ambiguous = true
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ambiguous response: %v", err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			result, replayed, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id)
			if err != nil || !replayed || result.Status != "applied" {
				t.Errorf("retry: %+v %v %v", result, replayed, err)
			}
		})
	}
	wg.Wait()
	for _, req := range provider.calls {
		if req != provider.calls[0] {
			t.Fatalf("retry identity changed: %+v", req)
		}
	}
	if provider.calls[0].CommandID != executioncontract.StartCommandID(id) {
		t.Fatal("noncanonical command")
	}
	if provider.state.FirstBroadcast {
		t.Fatal("start acceptance marked viewer-live")
	}
}

func TestAutonomousStartReadinessAndIdentityFailClosed(t *testing.T) {
	for _, scenario := range []string{"no-actor", "wrong-tenant", "wrong-business", "wrong-runtime", "wrong-generation", "runtime-generation", "not-ready", "missing-binding", "missing-media", "media-not-ready", "platform-not-ready", "unsupported", "terminal", "missing-destination", "dependency-failure"} {
		t.Run(scenario, func(t *testing.T) {
			control, p, id := autonomousFixture()
			expected, actor := id, "owner"
			switch scenario {
			case "no-actor":
				actor = ""
			case "wrong-tenant":
				expected.TenantID = "other"
			case "wrong-business":
				expected.BusinessSessionID = "other"
			case "wrong-runtime":
				expected.RuntimeSessionID = "other"
			case "wrong-generation":
				expected.Generation = "old"
			case "runtime-generation":
				p.state.Generation = "old"
			case "not-ready":
				p.state.RuntimeReady = false
			case "missing-binding":
				p.state.ApprovedEnvelopeHash = ""
			case "missing-media":
				p.state.MediaReadiness = nil
			case "media-not-ready":
				p.state.MediaReadiness.MediaReady = false
			case "platform-not-ready":
				p.state.MediaReadiness.PlatformReady = false
			case "unsupported":
				p.caps.Available = nil
			case "terminal":
				p.state.Phase = executioncontract.Ended
			case "missing-destination":
				p.state.MediaReadiness.DestinationID = ""
			case "dependency-failure":
				p.dependencyFailure = true
			}
			if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, actor, expected); err == nil {
				t.Fatal("invalid start accepted")
			}
			if len(p.calls) != 0 {
				t.Fatal("invalid start reached consumer")
			}
		})
	}
}

func TestAutonomousStartPreservesConsumerRejectionAndChecksReceipt(t *testing.T) {
	control, p, id := autonomousFixture()
	p.rejected = true
	outcome, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id)
	if err != nil || outcome.Status != "rejected" || outcome.ReasonCode != "stale_binding" {
		t.Fatalf("rejection lost: %+v %v", outcome, err)
	}
	p.badReceipt = true
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); err == nil {
		t.Fatal("forged receipt accepted")
	}
	if _, _, err := control.RequestExecutionCommand(context.Background(), id.TenantID, id.BusinessSessionID, "owner", "arbitrary", executioncontract.Start, time.Now(), id.Generation); err == nil {
		t.Fatal("start bypassed pinned identity")
	}
}
