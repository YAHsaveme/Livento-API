package domain

import (
	"errors"
	"time"
)

const (
	BudgetActionAllow     = "allow"
	BudgetActionDowngrade = "downgrade"
	BudgetActionLock      = "lock"
)

var (
	ErrBudgetLocked      = errors.New("monthly AI budget is locked")
	ErrBudgetUnavailable = errors.New("budget policy service is unavailable")
)

type BudgetDowngradeProfile struct {
	DisableVideo  bool   `json:"disable_video"`
	DisableImages bool   `json:"disable_images"`
	DisableFrames bool   `json:"disable_frames"`
	MaxResolution string `json:"max_resolution,omitempty"`
	MaxFrameRate  int    `json:"max_frame_rate,omitempty"`
	PreserveText  bool   `json:"preserve_text"`
	PreserveAudio bool   `json:"preserve_audio"`
}

type BudgetEvaluation struct {
	TenantID                   string         `json:"tenant_id"`
	RequestID                  string         `json:"request_id"`
	WorkloadType               string         `json:"workload_type"`
	EstimatedCostUSD           string         `json:"estimated_cost_usd"`
	DowngradedEstimatedCostUSD string         `json:"downgraded_estimated_cost_usd"`
	Metadata                   map[string]any `json:"metadata,omitempty"`
}

type BudgetDecision struct {
	ID                        string                  `json:"id"`
	TenantID                  string                  `json:"tenant_id"`
	RequestID                 string                  `json:"request_id"`
	WorkloadType              string                  `json:"workload_type"`
	Action                    string                  `json:"action"`
	Reason                    string                  `json:"reason"`
	Currency                  string                  `json:"currency"`
	PolicyVersion             int64                   `json:"policy_version"`
	OriginalEstimatedCostUSD  string                  `json:"original_estimated_cost_usd"`
	EffectiveEstimatedCostUSD string                  `json:"effective_estimated_cost_usd"`
	ProjectedCostUSD          string                  `json:"projected_cost_usd"`
	RemainingCostUSD          string                  `json:"remaining_cost_usd"`
	MonthlyLimitUSD           string                  `json:"monthly_limit_usd"`
	UtilizationBPS            int64                   `json:"utilization_bps"`
	ReservationExpiresAt      *time.Time              `json:"reservation_expires_at,omitempty"`
	DowngradeProfile          *BudgetDowngradeProfile `json:"downgrade_profile,omitempty"`
}
