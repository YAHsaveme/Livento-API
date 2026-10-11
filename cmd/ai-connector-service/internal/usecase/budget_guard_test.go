package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type fakeBudgetClient struct {
	decision   domain.BudgetDecision
	err        error
	evaluation domain.BudgetEvaluation
	releases   int
}

func (f *fakeBudgetClient) Evaluate(_ context.Context, evaluation domain.BudgetEvaluation) (domain.BudgetDecision, error) {
	f.evaluation = evaluation
	return f.decision, f.err
}

func (f *fakeBudgetClient) Release(_ context.Context, _, _, _ string) error {
	f.releases++
	return nil
}

func TestBudgetGuardDowngradesGenerationMedia(t *testing.T) {
	client := &fakeBudgetClient{decision: domain.BudgetDecision{
		Action: domain.BudgetActionDowngrade,
		DowngradeProfile: &domain.BudgetDowngradeProfile{
			DisableVideo: true, DisableImages: true, DisableFrames: true,
			PreserveText: true, PreserveAudio: true, MaxResolution: "720p", MaxFrameRate: 15,
		},
	}}
	guard := NewBudgetGuard(client, NewBudgetEstimator(DefaultBudgetCostRates()), false, nil)
	config, decision, err := guard.EvaluateGeneration(context.Background(), "tenant-1", "job-1", domain.GenerationInput{
		Type: domain.InputTypeScript, Script: "Xin chao khach hang",
	}, domain.GenerationConfig{
		Output:     domain.OutputConfig{Text: true, Audio: true, Images: true, Video: true, Frames: true},
		Resolution: "1080p", FrameRate: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision == nil || config.Output.Video || config.Output.Images || config.Output.Frames {
		t.Fatalf("media output was not downgraded: %#v", config)
	}
	if !config.Output.Text || !config.Output.Audio || config.Resolution != "720p" || config.FrameRate != 15 {
		t.Fatalf("unexpected effective config: %#v", config)
	}
	if client.evaluation.EstimatedCostUSD == client.evaluation.DowngradedEstimatedCostUSD {
		t.Fatal("downgraded estimate should be lower for media output")
	}
}

func TestBudgetGuardLocksWithoutChangingRequest(t *testing.T) {
	client := &fakeBudgetClient{decision: domain.BudgetDecision{Action: domain.BudgetActionLock, Reason: "lock_threshold_reached"}}
	guard := NewBudgetGuard(client, nil, false, nil)
	_, _, err := guard.EvaluateGeneration(context.Background(), "tenant-1", "job-1", domain.GenerationInput{Script: "demo"}, domain.GenerationConfig{})
	if !errors.Is(err, domain.ErrBudgetLocked) {
		t.Fatalf("error = %v, want ErrBudgetLocked", err)
	}
}

func TestBudgetGuardFailureModes(t *testing.T) {
	client := &fakeBudgetClient{err: errors.New("usage service unavailable")}
	closed := NewBudgetGuard(client, nil, false, nil)
	if _, _, err := closed.EvaluateLiveChat(context.Background(), domain.LiveChatInputRequest{TenantID: "tenant-1", RequestID: "req-1"}); !errors.Is(err, domain.ErrBudgetUnavailable) {
		t.Fatalf("fail-closed error = %v", err)
	}
	open := NewBudgetGuard(client, nil, true, nil)
	if _, decision, err := open.EvaluateLiveChat(context.Background(), domain.LiveChatInputRequest{TenantID: "tenant-1", RequestID: "req-1"}); err != nil || decision != nil {
		t.Fatalf("fail-open decision/error = %#v/%v", decision, err)
	}
}

func TestBudgetEstimatorUsesSceneDuration(t *testing.T) {
	estimator := NewBudgetEstimator(BudgetCostRates{BaseRequestMicros: 100, VideoPerSecondMicros: 1_000})
	estimate := estimator.EstimateGeneration(domain.GenerationInput{
		Script: "demo", SceneBreakdown: []domain.SceneBreakdown{{DurationMS: 1_100}, {DurationMS: 2_100}},
	}, domain.GenerationConfig{Output: domain.OutputConfig{Video: true}})
	if estimate.DurationSeconds != 4 || estimate.OriginalMicros != 4_100 || estimate.DowngradedMicros != 100 {
		t.Fatalf("estimate = %#v", estimate)
	}
}

func TestRuntimeEstimateOverrideDoesNotChangeGenerationPrices(t *testing.T) {
	rates := DefaultBudgetCostRates()
	rates.RuntimePerSecondMicros = 8_334
	estimator := NewBudgetEstimator(rates)
	if got := estimator.EstimateRuntimeSession(3600).OriginalUSD(); got != "30.002900" {
		t.Fatalf("runtime estimate = %s", got)
	}
	input := domain.GenerationInput{Script: "demo", SceneBreakdown: []domain.SceneBreakdown{{DurationMS: 3600000}}}
	config := domain.GenerationConfig{Output: domain.OutputConfig{Video: true, Audio: true}}
	if estimator.EstimateGeneration(input, config) != NewBudgetEstimator(DefaultBudgetCostRates()).EstimateGeneration(input, config) {
		t.Fatal("runtime override changed generation price")
	}
	if got := estimator.EstimateRuntimeSession(7200).OriginalUSD(); got != "60.005300" {
		t.Fatalf("two provider-hours = %s", got)
	}
}

func TestBudgetGuardEvaluatesRuntimeSessionAsNonDowngradable(t *testing.T) {
	client := &fakeBudgetClient{decision: domain.BudgetDecision{
		Action: domain.BudgetActionDowngrade,
		Reason: "downgrade_threshold_reached",
	}}
	guard := NewBudgetGuard(client, NewBudgetEstimator(BudgetCostRates{
		AudioPerSecondMicros: 10,
		VideoPerSecondMicros: 100,
	}), false, nil)

	_, err := guard.EvaluateRuntimeSession(
		context.Background(),
		"tenant-1",
		"ai-runtime-session:mapping-1",
		"stream-1",
		60,
	)
	if !errors.Is(err, domain.ErrBudgetLocked) {
		t.Fatalf("error = %v, want fail-closed lock for an unsupported downgrade", err)
	}
	if client.evaluation.WorkloadType != "ai_runtime_session" {
		t.Fatalf("workload type = %q", client.evaluation.WorkloadType)
	}
	if client.evaluation.EstimatedCostUSD != client.evaluation.DowngradedEstimatedCostUSD {
		t.Fatal("runtime estimates must match because the provider has no safe downgrade control")
	}
}
