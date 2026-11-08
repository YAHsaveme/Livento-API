package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func loadOpenAPI(t *testing.T, name string) map[string]any {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi", name))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(content, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

// Group 1: the credit wallet's internal routes and the plan's credit_granted field are part of the documented contract.
func TestCreditWalletOpenAPIDocumentsRoutesAndPlanCredit(t *testing.T) {
	local := loadOpenAPI(t, "livento-local.openapi.yaml")
	paths, _ := local["paths"].(map[string]any)
	for path, method := range map[string]string{
		"/internal/v1/credit-wallet/grants":                        "post",
		"/internal/v1/credit-wallet/consumptions":                  "post",
		"/internal/v1/credit-wallet/refunds":                       "post",
		"/internal/v1/credit-wallet/tenants/{tenantID}/summary":    "get",
		"/internal/v1/credit-wallet/tenants/{tenantID}/admin-view": "get",
		"/internal/v1/live-credits/deductions":                     "post",
		"/internal/v1/live-credits/tenants/{tenantID}/admin-view":  "get",
	} {
		item, ok := paths[path].(map[string]any)
		if !ok {
			t.Errorf("wallet route %s is not documented", path)
			continue
		}
		op, _ := item[method].(map[string]any)
		if op == nil || op["security"] == nil {
			t.Errorf("%s %s must be documented with the internal secret security", method, path)
		}
	}
	customer := loadOpenAPI(t, "customer.openapi.yaml")
	plan, ok := resolveOpenAPIRef(customer, "#/components/schemas/ServicePlan")
	if !ok {
		t.Fatal("ServicePlan schema missing")
	}
	properties, _ := plan.(map[string]any)["properties"].(map[string]any)
	if _, ok := properties["credit_granted"]; !ok {
		t.Error("ServicePlan must expose credit_granted")
	}
}

// The consume endpoint documents the fence: a refund of a missing consumption closes the key for later consumes.
func TestCreditWalletConsumeDocumentsTheFencedKeyError(t *testing.T) {
	local := loadOpenAPI(t, "livento-local.openapi.yaml")
	paths, _ := local["paths"].(map[string]any)
	consume, _ := paths["/internal/v1/credit-wallet/consumptions"].(map[string]any)
	op, _ := consume["post"].(map[string]any)
	responses, _ := op["responses"].(map[string]any)
	conflict, _ := responses["409"].(map[string]any)
	if text, _ := conflict["description"].(string); !strings.Contains(text, "CREDIT_CONSUMPTION_FENCED") {
		t.Fatalf("the consume 409 must document CREDIT_CONSUMPTION_FENCED, got %q", text)
	}
}

// The refund endpoint documents fence_if_missing (default false) and the 404 with its side effect.
func TestCreditWalletRefundDocumentsFenceIfMissing(t *testing.T) {
	local := loadOpenAPI(t, "livento-local.openapi.yaml")
	paths, _ := local["paths"].(map[string]any)
	refund, _ := paths["/internal/v1/credit-wallet/refunds"].(map[string]any)
	op, _ := refund["post"].(map[string]any)
	body, _ := op["requestBody"].(map[string]any)
	schema := body["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	field, _ := schema["properties"].(map[string]any)["fence_if_missing"].(map[string]any)
	if field == nil || field["default"] != false || !strings.Contains(field["description"].(string), "CREDIT_CONSUMPTION_FENCED") {
		t.Fatalf("fence_if_missing must be documented with default false: %v", field)
	}
	for _, required := range schema["required"].([]any) {
		if required == "fence_if_missing" {
			t.Fatal("fence_if_missing must be optional")
		}
	}
	notFound, _ := op["responses"].(map[string]any)["404"].(map[string]any)
	if text, _ := notFound["description"].(string); !strings.Contains(text, "fence_if_missing") {
		t.Fatalf("the refund 404 and its side effect must be documented: %q", text)
	}
}
