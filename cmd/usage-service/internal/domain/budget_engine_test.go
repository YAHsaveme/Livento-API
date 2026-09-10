package domain

import (
	"testing"
	"time"
)

func TestEvaluateBudgetActions(t *testing.T) {
	now := time.Date(2026, time.July, 10, 8, 0, 0, 0, time.UTC)
	policy := validPolicy()
	tests := []struct {
		name        string
		actualUSD   string
		reservedUSD string
		estimateUSD string
		downUSD     string
		action      string
		reason      string
		effective   string
	}{
		{name: "allow below threshold", actualUSD: "20", reservedUSD: "10", estimateUSD: "5", downUSD: "2", action: BudgetActionAllow, reason: BudgetReasonWithinBudget, effective: "5.000000"},
		{name: "downgrade at soft threshold", actualUSD: "70", reservedUSD: "5", estimateUSD: "5", downUSD: "2", action: BudgetActionDowngrade, reason: BudgetReasonDowngradeThreshold, effective: "2.000000"},
		{name: "downgrade avoids hard limit", actualUSD: "95", reservedUSD: "0", estimateUSD: "10", downUSD: "2", action: BudgetActionDowngrade, reason: BudgetReasonDowngradeAvoidedLock, effective: "2.000000"},
		{name: "lock when downgraded cost reaches hard limit", actualUSD: "98", reservedUSD: "1", estimateUSD: "10", downUSD: "1", action: BudgetActionLock, reason: BudgetReasonDowngradedCostExceeds, effective: "0.000000"},
		{name: "lock when already exhausted", actualUSD: "100", reservedUSD: "0", estimateUSD: "1", downUSD: "0", action: BudgetActionLock, reason: BudgetReasonLockThreshold, effective: "0.000000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, _ := ParseUSD(tt.actualUSD)
			reserved, _ := ParseUSD(tt.reservedUSD)
			estimate, _ := ParseUSD(tt.estimateUSD)
			down, _ := ParseUSD(tt.downUSD)
			decision, err := EvaluateBudget(policy, BudgetSnapshot{
				PeriodStart:  now,
				PeriodEnd:    now.AddDate(0, 1, 0),
				ActualCost:   actual,
				ReservedCost: reserved,
				EvaluatedAt:  now,
			}, validRequest(estimate, down))
			if err != nil {
				t.Fatalf("EvaluateBudget() error = %v", err)
			}
			if decision.Action != tt.action || decision.Reason != tt.reason {
				t.Fatalf("decision = %s/%s, want %s/%s", decision.Action, decision.Reason, tt.action, tt.reason)
			}
			if got := decision.EffectiveEstimatedCost.USDString(); got != tt.effective {
				t.Fatalf("effective cost = %s, want %s", got, tt.effective)
			}
		})
	}
}

func TestEvaluateBudgetDisabledPolicyAllowsRequest(t *testing.T) {
	policy := validPolicy()
	policy.Enabled = false
	decision, err := EvaluateBudget(policy, BudgetSnapshot{EvaluatedAt: time.Now()}, validRequest(150*MicrosPerUSD, 20*MicrosPerUSD))
	if err != nil {
		t.Fatal(err)
	}
	if decision.Action != BudgetActionAllow || decision.Reason != BudgetReasonPolicyDisabled {
		t.Fatalf("unexpected decision: %+v", decision)
	}
}

func TestParseUSDIsExact(t *testing.T) {
	amount, err := ParseUSD("123.456789")
	if err != nil {
		t.Fatal(err)
	}
	if amount != 123_456_789 || amount.USDString() != "123.456789" {
		t.Fatalf("unexpected amount: %d / %s", amount, amount.USDString())
	}
	if _, err := ParseUSD("1.1234567"); err == nil {
		t.Fatal("expected precision validation error")
	}
}

func validPolicy() BudgetPolicy {
	return BudgetPolicy{
		TenantID: "tenant-1", Enabled: true, Currency: "USD", MonthlyLimit: 100 * MicrosPerUSD,
		DowngradeThresholdBPS: 8_000, LockThresholdBPS: 10_000, ReservationTTLSeconds: 900,
		DowngradeProfile: DefaultDowngradeProfile(), Version: 1,
	}
}

func validRequest(estimate, downgraded Money) BudgetEvaluationRequest {
	return BudgetEvaluationRequest{
		TenantID: "tenant-1", RequestID: "request-1", WorkloadType: "generation",
		EstimatedCost: estimate, DowngradedEstimatedCost: downgraded, RequestFingerprint: "fingerprint",
	}
}
