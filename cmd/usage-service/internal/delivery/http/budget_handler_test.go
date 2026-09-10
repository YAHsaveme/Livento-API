package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

type budgetApplicationStub struct {
	decision domain.BudgetDecision
	request  domain.BudgetEvaluationRequest
}

func (s *budgetApplicationStub) Evaluate(_ context.Context, request domain.BudgetEvaluationRequest) (domain.BudgetDecision, error) {
	s.request = request
	return s.decision, nil
}
func (*budgetApplicationStub) Release(context.Context, string, string, string) error { return nil }
func (*budgetApplicationStub) GetPolicy(context.Context, string) (domain.BudgetPolicy, error) {
	return domain.BudgetPolicy{}, nil
}
func (*budgetApplicationStub) UpdatePolicy(context.Context, domain.BudgetPolicyUpdate) (domain.BudgetPolicy, error) {
	return domain.BudgetPolicy{}, nil
}
func (*budgetApplicationStub) GetSummary(context.Context, string) (domain.BudgetSummary, error) {
	return domain.BudgetSummary{}, nil
}

func TestBudgetHandlerInternalEvaluationRequiresSecret(t *testing.T) {
	handler := NewBudgetHandler(&budgetApplicationStub{}, "shared-secret")
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/budget/evaluate", strings.NewReader(`{}`))
	handler.Evaluate(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
}

func TestBudgetHandlerInternalEvaluationReturnsDecision(t *testing.T) {
	now := time.Date(2026, time.July, 11, 1, 0, 0, 0, time.UTC)
	stub := &budgetApplicationStub{decision: domain.BudgetDecision{
		ID: "decision-1", TenantID: "tenant-1", RequestID: "request-1", WorkloadType: "generation",
		Action: domain.BudgetActionDowngrade, Reason: domain.BudgetReasonDowngradeThreshold, Currency: "USD",
		CreatedAt: now, PeriodStart: now, PeriodEnd: now.AddDate(0, 1, 0),
	}}
	handler := NewBudgetHandler(stub, "shared-secret")
	router := chi.NewRouter()
	router.Post("/internal/v1/budget/evaluate", handler.Evaluate)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/budget/evaluate", strings.NewReader(`{
      "tenant_id":"tenant-1",
      "request_id":"request-1",
      "workload_type":"generation",
      "estimated_cost_usd":"1.000000",
      "downgraded_estimated_cost_usd":"0.250000"
    }`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Livento-Internal-Secret", "shared-secret")
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if stub.request.EstimatedCost != domain.MicrosPerUSD || stub.request.DowngradedEstimatedCost != domain.MicrosPerUSD/4 {
		t.Fatalf("request costs = %d/%d", stub.request.EstimatedCost, stub.request.DowngradedEstimatedCost)
	}
	if !strings.Contains(recorder.Body.String(), `"action":"downgrade"`) {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}
