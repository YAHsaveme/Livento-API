package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	BudgetActionAllow     = "allow"
	BudgetActionDowngrade = "downgrade"
	BudgetActionLock      = "lock"

	BudgetReasonPolicyDisabled           = "policy_disabled"
	BudgetReasonWithinBudget             = "within_budget"
	BudgetReasonDowngradeThreshold       = "downgrade_threshold_reached"
	BudgetReasonDowngradeAvoidedLock     = "downgrade_avoided_lock"
	BudgetReasonLockThreshold            = "lock_threshold_reached"
	BudgetReasonDowngradedCostExceeds    = "downgraded_cost_exceeds_lock"
	BudgetReservationActive              = "active"
	BudgetReservationCommitted           = "committed"
	BudgetReservationReleased            = "released"
	BudgetReservationExpired             = "expired"
	BudgetDefaultDowngradeThresholdBPS   = int32(8_000)
	BudgetDefaultLockThresholdBPS        = int32(10_000)
	BudgetDefaultReservationTTLSeconds   = int32(900)
	BudgetMaximumReservationTTLSeconds   = int32(86_400)
	BudgetMinimumReservationTTLSeconds   = int32(30)
	BudgetDefaultMaximumFrameRate        = int32(15)
	BudgetMaximumSupportedThresholdBasis = int32(10_000)
)

var (
	ErrBudgetInvalid         = errors.New("budget policy input invalid")
	ErrBudgetPolicyNotFound  = errors.New("budget policy not found")
	ErrBudgetVersionConflict = errors.New("budget policy version conflict")
	ErrBudgetRequestConflict = errors.New("budget request conflict")
)

type DowngradeProfile struct {
	DisableVideo  bool   `json:"disable_video"`
	DisableImages bool   `json:"disable_images"`
	DisableFrames bool   `json:"disable_frames"`
	MaxResolution string `json:"max_resolution,omitempty"`
	MaxFrameRate  int32  `json:"max_frame_rate,omitempty"`
	PreserveText  bool   `json:"preserve_text"`
	PreserveAudio bool   `json:"preserve_audio"`
}

func DefaultDowngradeProfile() DowngradeProfile {
	return DowngradeProfile{
		DisableVideo:  true,
		DisableImages: true,
		DisableFrames: true,
		MaxResolution: "720p",
		MaxFrameRate:  BudgetDefaultMaximumFrameRate,
		PreserveText:  true,
		PreserveAudio: true,
	}
}

type BudgetPolicy struct {
	TenantID              string
	Enabled               bool
	Currency              string
	MonthlyLimit          Money
	DowngradeThresholdBPS int32
	LockThresholdBPS      int32
	ReservationTTLSeconds int32
	DowngradeProfile      DowngradeProfile
	Version               int64
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

func (p BudgetPolicy) Validate() error {
	if strings.TrimSpace(p.TenantID) == "" {
		return fmt.Errorf("%w: tenant_id is required", ErrBudgetInvalid)
	}
	if p.Currency != "USD" {
		return fmt.Errorf("%w: only USD is supported", ErrBudgetInvalid)
	}
	if p.MonthlyLimit < 0 {
		return fmt.Errorf("%w: monthly limit cannot be negative", ErrBudgetInvalid)
	}
	if p.DowngradeThresholdBPS <= 0 || p.DowngradeThresholdBPS >= p.LockThresholdBPS {
		return fmt.Errorf("%w: downgrade threshold must be lower than lock threshold", ErrBudgetInvalid)
	}
	if p.LockThresholdBPS > BudgetMaximumSupportedThresholdBasis {
		return fmt.Errorf("%w: lock threshold cannot exceed 100 percent", ErrBudgetInvalid)
	}
	if p.ReservationTTLSeconds < BudgetMinimumReservationTTLSeconds || p.ReservationTTLSeconds > BudgetMaximumReservationTTLSeconds {
		return fmt.Errorf("%w: reservation TTL must be between %d and %d seconds", ErrBudgetInvalid, BudgetMinimumReservationTTLSeconds, BudgetMaximumReservationTTLSeconds)
	}
	if p.DowngradeProfile.MaxFrameRate < 0 {
		return fmt.Errorf("%w: maximum frame rate cannot be negative", ErrBudgetInvalid)
	}
	if !p.DowngradeProfile.DisableVideo || !p.DowngradeProfile.DisableImages || !p.DowngradeProfile.DisableFrames {
		return fmt.Errorf("%w: downgrade profile must disable video, images and frames", ErrBudgetInvalid)
	}
	if !p.DowngradeProfile.PreserveText && !p.DowngradeProfile.PreserveAudio {
		return fmt.Errorf("%w: downgrade profile must preserve text or audio", ErrBudgetInvalid)
	}
	return nil
}

type BudgetSnapshot struct {
	PeriodStart  time.Time
	PeriodEnd    time.Time
	ActualCost   Money
	ReservedCost Money
	EvaluatedAt  time.Time
}

type BudgetEvaluationRequest struct {
	TenantID                string
	RequestID               string
	WorkloadType            string
	EstimatedCost           Money
	DowngradedEstimatedCost Money
	RequestFingerprint      string
	Metadata                map[string]any
}

func (r BudgetEvaluationRequest) Validate() error {
	if strings.TrimSpace(r.TenantID) == "" || strings.TrimSpace(r.RequestID) == "" || strings.TrimSpace(r.WorkloadType) == "" {
		return fmt.Errorf("%w: tenant_id, request_id and workload_type are required", ErrBudgetInvalid)
	}
	if r.EstimatedCost < 0 || r.DowngradedEstimatedCost < 0 {
		return fmt.Errorf("%w: estimated costs cannot be negative", ErrBudgetInvalid)
	}
	if r.DowngradedEstimatedCost > r.EstimatedCost {
		return fmt.Errorf("%w: downgraded estimate cannot exceed standard estimate", ErrBudgetInvalid)
	}
	if strings.TrimSpace(r.RequestFingerprint) == "" {
		return fmt.Errorf("%w: request fingerprint is required", ErrBudgetInvalid)
	}
	return nil
}

type BudgetDecision struct {
	ID                     string
	TenantID               string
	RequestID              string
	WorkloadType           string
	Action                 string
	Reason                 string
	Currency               string
	PolicyVersion          int64
	OriginalEstimatedCost  Money
	EffectiveEstimatedCost Money
	ActualCost             Money
	ReservedCost           Money
	ProjectedCost          Money
	RemainingCost          Money
	MonthlyLimit           Money
	DowngradeThreshold     Money
	LockThreshold          Money
	UtilizationBPS         int64
	PeriodStart            time.Time
	PeriodEnd              time.Time
	ReservationExpiresAt   *time.Time
	DowngradeProfile       *DowngradeProfile
	CreatedAt              time.Time
}

type BudgetSummary struct {
	Policy         BudgetPolicy
	Snapshot       BudgetSnapshot
	CurrentAction  string
	CurrentReason  string
	UsedCost       Money
	RemainingCost  Money
	UtilizationBPS int64
}

type BudgetPolicyUpdate struct {
	TenantID              string
	Enabled               bool
	MonthlyLimit          Money
	DowngradeThresholdBPS int32
	LockThresholdBPS      int32
	ReservationTTLSeconds int32
	DowngradeProfile      DowngradeProfile
	ExpectedVersion       int64
	UpdatedBy             string
}

type BudgetEvaluator func(BudgetPolicy, BudgetSnapshot, BudgetEvaluationRequest) (BudgetDecision, error)

type BudgetRepository interface {
	EvaluateAndReserve(context.Context, BudgetEvaluationRequest, BudgetEvaluator) (BudgetDecision, error)
	ReleaseReservation(context.Context, string, string, string) error
	GetPolicy(context.Context, string) (BudgetPolicy, error)
	UpdatePolicy(context.Context, BudgetPolicyUpdate) (BudgetPolicy, error)
	GetSummary(context.Context, string, time.Time) (BudgetSummary, error)
}
