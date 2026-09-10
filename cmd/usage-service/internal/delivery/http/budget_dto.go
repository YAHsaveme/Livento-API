package httpdelivery

import (
	"fmt"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

type downgradeProfileDTO struct {
	DisableVideo  bool   `json:"disable_video"`
	DisableImages bool   `json:"disable_images"`
	DisableFrames bool   `json:"disable_frames"`
	MaxResolution string `json:"max_resolution,omitempty"`
	MaxFrameRate  int32  `json:"max_frame_rate,omitempty"`
	PreserveText  bool   `json:"preserve_text"`
	PreserveAudio bool   `json:"preserve_audio"`
}

type budgetPolicyDTO struct {
	TenantID              string              `json:"tenant_id"`
	Enabled               bool                `json:"enabled"`
	Currency              string              `json:"currency"`
	MonthlyLimitUSD       string              `json:"monthly_limit_usd"`
	DowngradeThresholdBPS int32               `json:"downgrade_threshold_bps"`
	LockThresholdBPS      int32               `json:"lock_threshold_bps"`
	ReservationTTLSeconds int32               `json:"reservation_ttl_seconds"`
	DowngradeProfile      downgradeProfileDTO `json:"downgrade_profile"`
	Version               int64               `json:"version"`
	CreatedAt             time.Time           `json:"created_at"`
	UpdatedAt             time.Time           `json:"updated_at"`
}

type budgetSnapshotDTO struct {
	PeriodStart     time.Time `json:"period_start"`
	PeriodEnd       time.Time `json:"period_end"`
	ActualCostUSD   string    `json:"actual_cost_usd"`
	ReservedCostUSD string    `json:"reserved_cost_usd"`
	EvaluatedAt     time.Time `json:"evaluated_at"`
}

type budgetSummaryDTO struct {
	Policy           budgetPolicyDTO   `json:"policy"`
	Snapshot         budgetSnapshotDTO `json:"snapshot"`
	CurrentAction    string            `json:"current_action"`
	CurrentReason    string            `json:"current_reason"`
	UsedCostUSD      string            `json:"used_cost_usd"`
	RemainingCostUSD string            `json:"remaining_cost_usd"`
	UtilizationBPS   int64             `json:"utilization_bps"`
}

type budgetDecisionDTO struct {
	ID                        string               `json:"id"`
	TenantID                  string               `json:"tenant_id"`
	RequestID                 string               `json:"request_id"`
	WorkloadType              string               `json:"workload_type"`
	Action                    string               `json:"action"`
	Reason                    string               `json:"reason"`
	Currency                  string               `json:"currency"`
	PolicyVersion             int64                `json:"policy_version"`
	OriginalEstimatedCostUSD  string               `json:"original_estimated_cost_usd"`
	EffectiveEstimatedCostUSD string               `json:"effective_estimated_cost_usd"`
	ActualCostUSD             string               `json:"actual_cost_usd"`
	ReservedCostUSD           string               `json:"reserved_cost_usd"`
	ProjectedCostUSD          string               `json:"projected_cost_usd"`
	RemainingCostUSD          string               `json:"remaining_cost_usd"`
	MonthlyLimitUSD           string               `json:"monthly_limit_usd"`
	DowngradeThresholdUSD     string               `json:"downgrade_threshold_usd"`
	LockThresholdUSD          string               `json:"lock_threshold_usd"`
	UtilizationBPS            int64                `json:"utilization_bps"`
	PeriodStart               time.Time            `json:"period_start"`
	PeriodEnd                 time.Time            `json:"period_end"`
	ReservationExpiresAt      *time.Time           `json:"reservation_expires_at,omitempty"`
	DowngradeProfile          *downgradeProfileDTO `json:"downgrade_profile,omitempty"`
	CreatedAt                 time.Time            `json:"created_at"`
}

type evaluateBudgetRequestDTO struct {
	TenantID                   string         `json:"tenant_id"`
	RequestID                  string         `json:"request_id"`
	WorkloadType               string         `json:"workload_type"`
	EstimatedCostUSD           string         `json:"estimated_cost_usd"`
	DowngradedEstimatedCostUSD string         `json:"downgraded_estimated_cost_usd"`
	Metadata                   map[string]any `json:"metadata,omitempty"`
}

func (d evaluateBudgetRequestDTO) domainRequest() (domain.BudgetEvaluationRequest, error) {
	estimated, err := domain.ParseUSD(d.EstimatedCostUSD)
	if err != nil {
		return domain.BudgetEvaluationRequest{}, fmt.Errorf("estimated_cost_usd: %w", err)
	}
	downgraded, err := domain.ParseUSD(d.DowngradedEstimatedCostUSD)
	if err != nil {
		return domain.BudgetEvaluationRequest{}, fmt.Errorf("downgraded_estimated_cost_usd: %w", err)
	}
	return domain.BudgetEvaluationRequest{
		TenantID: d.TenantID, RequestID: d.RequestID, WorkloadType: d.WorkloadType,
		EstimatedCost: estimated, DowngradedEstimatedCost: downgraded, Metadata: d.Metadata,
	}, nil
}

type updateBudgetPolicyDTO struct {
	Enabled               bool                `json:"enabled"`
	MonthlyLimitUSD       string              `json:"monthly_limit_usd"`
	DowngradeThresholdBPS int32               `json:"downgrade_threshold_bps"`
	LockThresholdBPS      int32               `json:"lock_threshold_bps"`
	ReservationTTLSeconds int32               `json:"reservation_ttl_seconds"`
	DowngradeProfile      downgradeProfileDTO `json:"downgrade_profile"`
	ExpectedVersion       int64               `json:"expected_version"`
}

type releaseBudgetRequestDTO struct {
	TenantID string `json:"tenant_id"`
	Reason   string `json:"reason"`
}

func policyDTO(policy domain.BudgetPolicy) budgetPolicyDTO {
	return budgetPolicyDTO{
		TenantID: policy.TenantID, Enabled: policy.Enabled, Currency: policy.Currency,
		MonthlyLimitUSD: policy.MonthlyLimit.USDString(), DowngradeThresholdBPS: policy.DowngradeThresholdBPS,
		LockThresholdBPS: policy.LockThresholdBPS, ReservationTTLSeconds: policy.ReservationTTLSeconds,
		DowngradeProfile: profileDTO(policy.DowngradeProfile), Version: policy.Version,
		CreatedAt: policy.CreatedAt, UpdatedAt: policy.UpdatedAt,
	}
}

func summaryDTO(summary domain.BudgetSummary) budgetSummaryDTO {
	return budgetSummaryDTO{
		Policy: policyDTO(summary.Policy),
		Snapshot: budgetSnapshotDTO{
			PeriodStart: summary.Snapshot.PeriodStart, PeriodEnd: summary.Snapshot.PeriodEnd,
			ActualCostUSD: summary.Snapshot.ActualCost.USDString(), ReservedCostUSD: summary.Snapshot.ReservedCost.USDString(),
			EvaluatedAt: summary.Snapshot.EvaluatedAt,
		},
		CurrentAction: summary.CurrentAction, CurrentReason: summary.CurrentReason,
		UsedCostUSD: summary.UsedCost.USDString(), RemainingCostUSD: summary.RemainingCost.USDString(),
		UtilizationBPS: summary.UtilizationBPS,
	}
}

func decisionDTO(decision domain.BudgetDecision) budgetDecisionDTO {
	dto := budgetDecisionDTO{
		ID: decision.ID, TenantID: decision.TenantID, RequestID: decision.RequestID, WorkloadType: decision.WorkloadType,
		Action: decision.Action, Reason: decision.Reason, Currency: decision.Currency, PolicyVersion: decision.PolicyVersion,
		OriginalEstimatedCostUSD:  decision.OriginalEstimatedCost.USDString(),
		EffectiveEstimatedCostUSD: decision.EffectiveEstimatedCost.USDString(), ActualCostUSD: decision.ActualCost.USDString(),
		ReservedCostUSD: decision.ReservedCost.USDString(), ProjectedCostUSD: decision.ProjectedCost.USDString(),
		RemainingCostUSD: decision.RemainingCost.USDString(), MonthlyLimitUSD: decision.MonthlyLimit.USDString(),
		DowngradeThresholdUSD: decision.DowngradeThreshold.USDString(), LockThresholdUSD: decision.LockThreshold.USDString(),
		UtilizationBPS: decision.UtilizationBPS, PeriodStart: decision.PeriodStart, PeriodEnd: decision.PeriodEnd,
		ReservationExpiresAt: decision.ReservationExpiresAt, CreatedAt: decision.CreatedAt,
	}
	if decision.DowngradeProfile != nil {
		profile := profileDTO(*decision.DowngradeProfile)
		dto.DowngradeProfile = &profile
	}
	return dto
}

func profileDTO(profile domain.DowngradeProfile) downgradeProfileDTO {
	return downgradeProfileDTO{
		DisableVideo: profile.DisableVideo, DisableImages: profile.DisableImages, DisableFrames: profile.DisableFrames,
		MaxResolution: profile.MaxResolution, MaxFrameRate: profile.MaxFrameRate,
		PreserveText: profile.PreserveText, PreserveAudio: profile.PreserveAudio,
	}
}

func (d downgradeProfileDTO) domainProfile() domain.DowngradeProfile {
	return domain.DowngradeProfile{
		DisableVideo: d.DisableVideo, DisableImages: d.DisableImages, DisableFrames: d.DisableFrames,
		MaxResolution: d.MaxResolution, MaxFrameRate: d.MaxFrameRate,
		PreserveText: d.PreserveText, PreserveAudio: d.PreserveAudio,
	}
}
