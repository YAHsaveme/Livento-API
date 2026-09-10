package usecase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestHTTPBudgetPolicyClientSendsSecretAndDecodesDecision(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/budget/evaluate" || r.Header.Get("X-Livento-Internal-Secret") != "shared-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    map[string]any{"id": "decision-1", "action": "downgrade", "reason": "downgrade_threshold_reached"},
		})
	}))
	defer server.Close()

	client := NewHTTPBudgetPolicyClient(server.URL, "shared-secret", time.Second)
	decision, err := client.Evaluate(context.Background(), domain.BudgetEvaluation{
		TenantID: "tenant-1", RequestID: "request-1", WorkloadType: "generation",
		EstimatedCostUSD: "1.000000", DowngradedEstimatedCostUSD: "0.200000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Action != domain.BudgetActionDowngrade || decision.ID != "decision-1" {
		t.Fatalf("decision = %#v", decision)
	}
}

func TestHTTPBudgetPolicyClientRejectsUnknownAction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"action":"unknown"}}`))
	}))
	defer server.Close()
	client := NewHTTPBudgetPolicyClient(server.URL, "secret", time.Second)
	if _, err := client.Evaluate(context.Background(), domain.BudgetEvaluation{}); err == nil {
		t.Fatal("expected invalid action error")
	}
}
