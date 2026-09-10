package usecase

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type BudgetGuard struct {
	client    BudgetPolicyClient
	estimator *BudgetEstimator
	failOpen  bool
	logger    *slog.Logger
}

func NewBudgetGuard(client BudgetPolicyClient, estimator *BudgetEstimator, failOpen bool, logger *slog.Logger) *BudgetGuard {
	if logger == nil {
		logger = slog.Default()
	}
	if estimator == nil {
		estimator = NewBudgetEstimator(DefaultBudgetCostRates())
	}
	return &BudgetGuard{client: client, estimator: estimator, failOpen: failOpen, logger: logger}
}

func (g *BudgetGuard) EvaluateGeneration(ctx context.Context, tenantID, requestID string, input domain.GenerationInput, config domain.GenerationConfig) (domain.GenerationConfig, *domain.BudgetDecision, error) {
	if g == nil {
		return config, nil, nil
	}
	estimate := g.estimator.EstimateGeneration(input, config)
	decision, err := g.evaluate(ctx, domain.BudgetEvaluation{
		TenantID: tenantID, RequestID: requestID, WorkloadType: "generation",
		EstimatedCostUSD: estimate.OriginalUSD(), DowngradedEstimatedCostUSD: estimate.DowngradedUSD(),
		Metadata: map[string]any{"duration_seconds": estimate.DurationSeconds, "character_count": estimate.CharacterCount, "image_count": estimate.ImageCount},
	})
	if err != nil {
		return config, nil, err
	}
	if decision == nil {
		return config, nil, nil
	}
	if decision.Action == domain.BudgetActionLock {
		return config, decision, fmt.Errorf("%w: %s", domain.ErrBudgetLocked, decision.Reason)
	}
	if decision.Action == domain.BudgetActionDowngrade {
		config = applyGenerationDowngrade(config, decision.DowngradeProfile)
	}
	return config, decision, nil
}

func (g *BudgetGuard) EvaluateLiveChat(ctx context.Context, request domain.LiveChatInputRequest) (domain.LiveChatInputRequest, *domain.BudgetDecision, error) {
	if g == nil {
		return request, nil, nil
	}
	estimate := g.estimator.EstimateLiveChat(request)
	decision, err := g.evaluate(ctx, domain.BudgetEvaluation{
		TenantID: request.TenantID, RequestID: request.RequestID, WorkloadType: "live_chat",
		EstimatedCostUSD: estimate.OriginalUSD(), DowngradedEstimatedCostUSD: estimate.DowngradedUSD(),
		Metadata: map[string]any{"duration_seconds": estimate.DurationSeconds, "character_count": estimate.CharacterCount, "stream_id": request.StreamID},
	})
	if err != nil {
		return request, nil, err
	}
	if decision == nil {
		return request, nil, nil
	}
	if decision.Action == domain.BudgetActionLock {
		return request, decision, fmt.Errorf("%w: %s", domain.ErrBudgetLocked, decision.Reason)
	}
	if decision.Action == domain.BudgetActionDowngrade {
		request.OutputRequested = applyLiveChatDowngrade(request.OutputRequested, decision.DowngradeProfile)
	}
	request.Metadata = cloneMap(request.Metadata)
	if request.Metadata == nil {
		request.Metadata = map[string]any{}
	}
	request.Metadata["budget_policy"] = budgetDecisionMetadata(*decision)
	return request, decision, nil
}

func (g *BudgetGuard) EvaluateRuntimeSession(
	ctx context.Context,
	tenantID string,
	requestID string,
	streamSessionID string,
	durationSeconds int64,
) (*domain.BudgetDecision, error) {
	if g == nil {
		return nil, nil
	}
	estimate := g.estimator.EstimateRuntimeSession(durationSeconds)
	decision, err := g.evaluate(ctx, domain.BudgetEvaluation{
		TenantID:                   tenantID,
		RequestID:                  requestID,
		WorkloadType:               "ai_runtime_session",
		EstimatedCostUSD:           estimate.OriginalUSD(),
		DowngradedEstimatedCostUSD: estimate.DowngradedUSD(),
		Metadata: map[string]any{
			"stream_id":        streamSessionID,
			"duration_seconds": estimate.DurationSeconds,
		},
	})
	if err != nil {
		return nil, err
	}
	if decision == nil {
		return nil, nil
	}
	if decision.Action == domain.BudgetActionLock {
		return decision, fmt.Errorf("%w: %s", domain.ErrBudgetLocked, decision.Reason)
	}
	if decision.Action == domain.BudgetActionDowngrade {
		return decision, fmt.Errorf("%w: runtime session cannot safely apply the requested downgrade profile", domain.ErrBudgetLocked)
	}
	return decision, nil
}

func (g *BudgetGuard) Release(ctx context.Context, tenantID, requestID, reason string) {
	if g == nil || g.client == nil {
		return
	}
	if err := g.client.Release(ctx, tenantID, requestID, reason); err != nil {
		g.logger.Warn("failed to release budget reservation", "tenant_id", tenantID, "request_id", requestID, "error", err)
	}
}

func (g *BudgetGuard) evaluate(ctx context.Context, evaluation domain.BudgetEvaluation) (*domain.BudgetDecision, error) {
	if g.client == nil {
		if g.failOpen {
			return nil, nil
		}
		return nil, domain.ErrBudgetUnavailable
	}
	decision, err := g.client.Evaluate(ctx, evaluation)
	if err == nil {
		return &decision, nil
	}
	if g.failOpen {
		g.logger.Warn("budget evaluation failed; continuing because fail-open is enabled", "tenant_id", evaluation.TenantID, "request_id", evaluation.RequestID, "error", err)
		return nil, nil
	}
	return nil, fmt.Errorf("%w: %v", domain.ErrBudgetUnavailable, err)
}

func applyGenerationDowngrade(config domain.GenerationConfig, profile *domain.BudgetDowngradeProfile) domain.GenerationConfig {
	if profile == nil {
		profile = &domain.BudgetDowngradeProfile{DisableVideo: true, DisableImages: true, DisableFrames: true, PreserveText: true, PreserveAudio: true}
	}
	if profile.DisableVideo {
		config.Output.Video = false
	}
	if profile.DisableImages {
		config.Output.Images = false
	}
	if profile.DisableFrames {
		config.Output.Frames = false
	}
	if !profile.PreserveText {
		config.Output.Text = false
	}
	if !profile.PreserveAudio {
		config.Output.Audio = false
	}
	if profile.MaxFrameRate > 0 && (config.FrameRate == 0 || config.FrameRate > profile.MaxFrameRate) {
		config.FrameRate = profile.MaxFrameRate
	}
	if profile.MaxResolution != "" {
		config.Resolution = lowerResolution(config.Resolution, profile.MaxResolution)
	}
	if !config.Output.Text && !config.Output.Audio && !config.Output.Images && !config.Output.Video && !config.Output.Frames {
		config.Output.Text = true
	}
	return config
}

func applyLiveChatDowngrade(output domain.LiveChatOutputRequested, profile *domain.BudgetDowngradeProfile) domain.LiveChatOutputRequested {
	if profile == nil {
		return domain.LiveChatOutputRequested{Text: true, Audio: output.Audio}
	}
	if profile.DisableVideo {
		output.Video = false
	}
	if !profile.PreserveText {
		output.Text = false
	}
	if !profile.PreserveAudio {
		output.Audio = false
	}
	if !output.Text && !output.Audio && !output.Video {
		output.Text = true
	}
	return output
}

func lowerResolution(current, maximum string) string {
	rank := map[string]int{"480p": 1, "720p": 2, "1080p": 3, "1440p": 4, "2160p": 5, "4k": 5}
	currentRank, currentKnown := rank[current]
	maximumRank, maximumKnown := rank[maximum]
	if !maximumKnown {
		return current
	}
	if !currentKnown || currentRank > maximumRank {
		return maximum
	}
	return current
}

func budgetDecisionMetadata(decision domain.BudgetDecision) map[string]any {
	return map[string]any{
		"decision_id": decision.ID, "action": decision.Action, "reason": decision.Reason,
		"policy_version": decision.PolicyVersion, "original_estimated_cost_usd": decision.OriginalEstimatedCostUSD,
		"effective_estimated_cost_usd": decision.EffectiveEstimatedCostUSD, "projected_cost_usd": decision.ProjectedCostUSD,
		"monthly_limit_usd": decision.MonthlyLimitUSD,
	}
}
