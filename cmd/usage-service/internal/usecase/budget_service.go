package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

type BudgetServiceOptions struct {
	Clock func() time.Time
}

type BudgetService struct {
	repository domain.BudgetRepository
	clock      func() time.Time
}

func NewBudgetService(repository domain.BudgetRepository, options BudgetServiceOptions) *BudgetService {
	clock := options.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &BudgetService{repository: repository, clock: clock}
}

func (s *BudgetService) Evaluate(ctx context.Context, request domain.BudgetEvaluationRequest) (domain.BudgetDecision, error) {
	if s == nil || s.repository == nil {
		return domain.BudgetDecision{}, fmt.Errorf("budget service is not configured")
	}
	fingerprint, err := budgetRequestFingerprint(request)
	if err != nil {
		return domain.BudgetDecision{}, err
	}
	request.RequestFingerprint = fingerprint
	if err := request.Validate(); err != nil {
		return domain.BudgetDecision{}, err
	}
	return s.repository.EvaluateAndReserve(ctx, request, domain.EvaluateBudget)
}

func (s *BudgetService) Release(ctx context.Context, tenantID, requestID, reason string) error {
	if s == nil || s.repository == nil {
		return fmt.Errorf("budget service is not configured")
	}
	return s.repository.ReleaseReservation(ctx, tenantID, requestID, reason)
}

func (s *BudgetService) GetPolicy(ctx context.Context, tenantID string) (domain.BudgetPolicy, error) {
	if s == nil || s.repository == nil {
		return domain.BudgetPolicy{}, fmt.Errorf("budget service is not configured")
	}
	return s.repository.GetPolicy(ctx, tenantID)
}

func (s *BudgetService) UpdatePolicy(ctx context.Context, update domain.BudgetPolicyUpdate) (domain.BudgetPolicy, error) {
	if s == nil || s.repository == nil {
		return domain.BudgetPolicy{}, fmt.Errorf("budget service is not configured")
	}
	return s.repository.UpdatePolicy(ctx, update)
}

func (s *BudgetService) GetSummary(ctx context.Context, tenantID string) (domain.BudgetSummary, error) {
	if s == nil || s.repository == nil {
		return domain.BudgetSummary{}, fmt.Errorf("budget service is not configured")
	}
	return s.repository.GetSummary(ctx, tenantID, s.clock().UTC())
}

func budgetRequestFingerprint(request domain.BudgetEvaluationRequest) (string, error) {
	payload := struct {
		TenantID          string         `json:"tenant_id"`
		RequestID         string         `json:"request_id"`
		WorkloadType      string         `json:"workload_type"`
		EstimatedCostUSD  string         `json:"estimated_cost_usd"`
		DowngradedCostUSD string         `json:"downgraded_estimated_cost_usd"`
		Metadata          map[string]any `json:"metadata,omitempty"`
	}{
		TenantID: request.TenantID, RequestID: request.RequestID, WorkloadType: request.WorkloadType,
		EstimatedCostUSD:  request.EstimatedCost.USDString(),
		DowngradedCostUSD: request.DowngradedEstimatedCost.USDString(), Metadata: request.Metadata,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("%w: fingerprint budget request: %v", domain.ErrBudgetInvalid, err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}
