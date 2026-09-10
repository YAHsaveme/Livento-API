package domain

import (
	"fmt"
	"math"
	"math/big"
)

func EvaluateBudget(policy BudgetPolicy, snapshot BudgetSnapshot, request BudgetEvaluationRequest) (BudgetDecision, error) {
	if err := policy.Validate(); err != nil {
		return BudgetDecision{}, err
	}
	if err := request.Validate(); err != nil {
		return BudgetDecision{}, err
	}
	baseCost, err := addMoney(snapshot.ActualCost, snapshot.ReservedCost)
	if err != nil {
		return BudgetDecision{}, fmt.Errorf("%w: current budget total: %v", ErrBudgetInvalid, err)
	}
	downgradeThreshold := moneyAtBasisPoints(policy.MonthlyLimit, policy.DowngradeThresholdBPS)
	lockThreshold := moneyAtBasisPoints(policy.MonthlyLimit, policy.LockThresholdBPS)

	decision := BudgetDecision{
		TenantID:               request.TenantID,
		RequestID:              request.RequestID,
		WorkloadType:           request.WorkloadType,
		Action:                 BudgetActionAllow,
		Reason:                 BudgetReasonWithinBudget,
		Currency:               policy.Currency,
		PolicyVersion:          policy.Version,
		OriginalEstimatedCost:  request.EstimatedCost,
		EffectiveEstimatedCost: request.EstimatedCost,
		ActualCost:             snapshot.ActualCost,
		ReservedCost:           snapshot.ReservedCost,
		MonthlyLimit:           policy.MonthlyLimit,
		DowngradeThreshold:     downgradeThreshold,
		LockThreshold:          lockThreshold,
		PeriodStart:            snapshot.PeriodStart,
		PeriodEnd:              snapshot.PeriodEnd,
		CreatedAt:              snapshot.EvaluatedAt,
	}

	if !policy.Enabled {
		decision.Reason = BudgetReasonPolicyDisabled
		return finalizeDecision(decision, baseCost)
	}
	if baseCost >= lockThreshold {
		decision.Action = BudgetActionLock
		decision.Reason = BudgetReasonLockThreshold
		decision.EffectiveEstimatedCost = 0
		return finalizeDecision(decision, baseCost)
	}

	standardProjected, err := addMoney(baseCost, request.EstimatedCost)
	if err != nil {
		return BudgetDecision{}, fmt.Errorf("%w: projected budget total: %v", ErrBudgetInvalid, err)
	}
	if standardProjected >= downgradeThreshold {
		downgradedProjected, err := addMoney(baseCost, request.DowngradedEstimatedCost)
		if err != nil {
			return BudgetDecision{}, fmt.Errorf("%w: downgraded budget total: %v", ErrBudgetInvalid, err)
		}
		if downgradedProjected >= lockThreshold {
			decision.Action = BudgetActionLock
			decision.Reason = BudgetReasonDowngradedCostExceeds
			decision.EffectiveEstimatedCost = 0
			return finalizeDecision(decision, baseCost)
		}
		decision.Action = BudgetActionDowngrade
		decision.Reason = BudgetReasonDowngradeThreshold
		if standardProjected >= lockThreshold {
			decision.Reason = BudgetReasonDowngradeAvoidedLock
		}
		decision.EffectiveEstimatedCost = request.DowngradedEstimatedCost
		profile := policy.DowngradeProfile
		decision.DowngradeProfile = &profile
	}

	return finalizeDecision(decision, baseCost)
}

func finalizeDecision(decision BudgetDecision, baseCost Money) (BudgetDecision, error) {
	projected, err := addMoney(baseCost, decision.EffectiveEstimatedCost)
	if err != nil {
		return BudgetDecision{}, err
	}
	decision.ProjectedCost = projected
	if projected < decision.MonthlyLimit {
		decision.RemainingCost = decision.MonthlyLimit - projected
	}
	if decision.MonthlyLimit > 0 {
		decision.UtilizationBPS = utilizationBasisPoints(projected, decision.MonthlyLimit)
	}
	return decision, nil
}

func utilizationBasisPoints(used, limit Money) int64 {
	if used <= 0 || limit <= 0 {
		return 0
	}
	numerator := new(big.Int).Mul(big.NewInt(int64(used)), big.NewInt(10_000))
	result := numerator.Div(numerator, big.NewInt(int64(limit)))
	if !result.IsInt64() {
		return math.MaxInt64
	}
	return result.Int64()
}
