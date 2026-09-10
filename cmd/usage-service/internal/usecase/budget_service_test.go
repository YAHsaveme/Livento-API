package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

func TestBudgetServiceCreatesStableFingerprint(t *testing.T) {
	repository := &budgetRepositoryStub{}
	service := NewBudgetService(repository, BudgetServiceOptions{})
	request := domain.BudgetEvaluationRequest{
		TenantID: "tenant-1", RequestID: "request-1", WorkloadType: "generation",
		EstimatedCost: domain.MicrosPerUSD, DowngradedEstimatedCost: domain.MicrosPerUSD / 2,
		Metadata: map[string]any{"model": "livento", "outputs": []string{"text", "audio"}},
	}
	if _, err := service.Evaluate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	first := repository.request.RequestFingerprint
	if len(first) != 64 {
		t.Fatalf("fingerprint length = %d", len(first))
	}
	if _, err := service.Evaluate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if repository.request.RequestFingerprint != first {
		t.Fatal("fingerprint is not stable")
	}
}

type budgetRepositoryStub struct {
	request domain.BudgetEvaluationRequest
}

func (s *budgetRepositoryStub) EvaluateAndReserve(_ context.Context, request domain.BudgetEvaluationRequest, evaluator domain.BudgetEvaluator) (domain.BudgetDecision, error) {
	s.request = request
	return domain.BudgetDecision{Action: domain.BudgetActionAllow}, nil
}

func (*budgetRepositoryStub) ReleaseReservation(context.Context, string, string, string) error {
	return nil
}
func (*budgetRepositoryStub) GetPolicy(context.Context, string) (domain.BudgetPolicy, error) {
	return domain.BudgetPolicy{}, nil
}
func (*budgetRepositoryStub) UpdatePolicy(context.Context, domain.BudgetPolicyUpdate) (domain.BudgetPolicy, error) {
	return domain.BudgetPolicy{}, nil
}
func (*budgetRepositoryStub) GetSummary(context.Context, string, time.Time) (domain.BudgetSummary, error) {
	return domain.BudgetSummary{}, nil
}
