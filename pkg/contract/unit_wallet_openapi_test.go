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

// The unit wallet's internal routes and the plan's three allowances are part of the documented contract.
func TestUnitWalletOpenAPIDocumentsRoutesAndPlanAllowances(t *testing.T) {
	local := loadOpenAPI(t, "livento-local.openapi.yaml")
	paths, _ := local["paths"].(map[string]any)
	for path, method := range map[string]string{
		"/internal/v1/unit-wallet/grants":                         "post",
		"/internal/v1/unit-wallet/consumptions":                   "post",
		"/internal/v1/unit-wallet/refunds":                        "post",
		"/internal/v1/unit-wallet/tenants/{tenantID}/summary":     "get",
		"/internal/v1/unit-wallet/tenants/{tenantID}/admin-view":  "get",
		"/internal/v1/live-credits/deductions":                    "post",
		"/internal/v1/live-credits/tenants/{tenantID}/admin-view": "get",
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
	for path := range paths {
		if strings.Contains(path, "credit-wallet") {
			t.Errorf("%s: the credit wallet no longer exists", path)
		}
	}
	// every unit wallet write names the kind it works on
	for _, path := range []string{"grants", "consumptions", "refunds"} {
		post := paths["/internal/v1/unit-wallet/"+path].(map[string]any)["post"].(map[string]any)
		schema := post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		kind, _ := props["unit_kind"].(map[string]any)
		if kind == nil || len(kind["enum"].([]any)) != 2 {
			t.Errorf("%s: unit_kind (photo | video) must be documented", path)
		}
		found := false
		for _, r := range schema["required"].([]any) {
			found = found || r == "unit_kind"
		}
		if !found {
			t.Errorf("%s: unit_kind must be required", path)
		}
	}
	customer := loadOpenAPI(t, "customer.openapi.yaml")
	plan, ok := resolveOpenAPIRef(customer, "#/components/schemas/ServicePlan")
	if !ok {
		t.Fatal("ServicePlan schema missing")
	}
	properties, _ := plan.(map[string]any)["properties"].(map[string]any)
	for _, field := range []string{"live_minutes", "photo_units", "video_units"} {
		if _, ok := properties[field]; !ok {
			t.Errorf("ServicePlan must expose %s", field)
		}
	}
	if _, ok := properties["credit_granted"]; ok {
		t.Error("ServicePlan must not expose credit_granted any more")
	}
}

// The consume endpoint documents the fence: a refund of a missing consumption closes the key for later consumes.
func TestUnitWalletConsumeDocumentsTheFencedKeyError(t *testing.T) {
	local := loadOpenAPI(t, "livento-local.openapi.yaml")
	paths, _ := local["paths"].(map[string]any)
	consume, _ := paths["/internal/v1/unit-wallet/consumptions"].(map[string]any)
	op, _ := consume["post"].(map[string]any)
	responses, _ := op["responses"].(map[string]any)
	conflict, _ := responses["409"].(map[string]any)
	if text, _ := conflict["description"].(string); !strings.Contains(text, "UNIT_CONSUMPTION_FENCED") {
		t.Fatalf("the consume 409 must document UNIT_CONSUMPTION_FENCED, got %q", text)
	}
}

// The refund endpoint documents fence_if_missing (default false) and the 404 with its side effect.
func TestUnitWalletRefundDocumentsFenceIfMissing(t *testing.T) {
	local := loadOpenAPI(t, "livento-local.openapi.yaml")
	paths, _ := local["paths"].(map[string]any)
	refund, _ := paths["/internal/v1/unit-wallet/refunds"].(map[string]any)
	op, _ := refund["post"].(map[string]any)
	body, _ := op["requestBody"].(map[string]any)
	schema := body["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	field, _ := schema["properties"].(map[string]any)["fence_if_missing"].(map[string]any)
	if field == nil || field["default"] != false || !strings.Contains(field["description"].(string), "UNIT_CONSUMPTION_FENCED") {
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

// The word "credit" is gone from the contracts of the photo/video products: the customer and admin media order contracts say
// nothing of it anywhere, and neither do the component schemas of the plan/wallet and report contracts (field names, enums, texts).
// What remains of the word elsewhere is the pre-existing live-minute wallet and its routes, listed in the PR description.
func TestPhotoVideoContractsNeverSayCredit(t *testing.T) {
	for _, name := range []string{"customer-media-orders.openapi.yaml", "platform-admin-media-orders.openapi.yaml"} {
		content, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi", name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(content)), "credit") {
			t.Errorf("%s still says credit", name)
		}
	}
	for _, name := range []string{"platform-admin-plans-wallet.openapi.yaml", "platform-admin-reports.openapi.yaml"} {
		content, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi", name))
		if err != nil {
			t.Fatal(err)
		}
		text := string(content)
		at := strings.Index(text, "\ncomponents:")
		if at < 0 {
			t.Fatalf("%s: components not found", name)
		}
		if strings.Contains(strings.ToLower(text[at:]), "credit") {
			t.Errorf("%s: a component schema still says credit", name)
		}
	}
}
