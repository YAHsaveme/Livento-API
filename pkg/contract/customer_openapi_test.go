package contract

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCustomerOpenAPIIncludesPricingCatalogAndEntitlements(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "openapi", "customer.openapi.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read customer OpenAPI: %v", err)
	}

	var document map[string]any
	if err := yaml.Unmarshal(content, &document); err != nil {
		t.Fatalf("parse customer OpenAPI YAML: %v", err)
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		t.Fatal("paths are missing")
	}
	for _, requiredPath := range []string{
		"/api/v1/customer/payments/capabilities",
		"/api/v1/customer/plans",
		"/api/v1/customer/plans/catalog",
		"/api/v1/customer/topups",
		"/api/v1/workspaces/{tenantID}/billing/checkout",
		"/api/v1/workspaces/{tenantID}/billing/subscription",
		"/api/v1/workspaces/{tenantID}/billing/entitlements",
		"/internal/v1/entitlements/consume",
	} {
		if _, exists := paths[requiredPath]; !exists {
			t.Errorf("required customer path %q is missing", requiredPath)
		}
	}
	for _, ref := range []string{
		"#/components/schemas/PaymentCapabilitiesEnvelope",
		"#/components/schemas/PaymentCapabilities",
		"#/components/schemas/PaymentProviderCapability",
		"#/components/schemas/ServicePlan",
		"#/components/schemas/PlanCatalog",
		"#/components/schemas/EntitlementDefinition",
		"#/components/schemas/Subscription",
	} {
		if _, ok := resolveOpenAPIRef(document, ref); !ok {
			t.Errorf("cannot resolve %s", ref)
		}
	}
}
