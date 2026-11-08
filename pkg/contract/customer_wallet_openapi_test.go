package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The customer wallet route is documented, served by the customer router, and never says "credit" in its contract.
func TestCustomerWalletOpenAPIMatchesRoute(t *testing.T) {
	doc := loadOpenAPI(t, "customer.openapi.yaml")
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths["/api/v1/workspaces/{tenantID}/wallet"].(map[string]any)
	get, _ := item["get"].(map[string]any)
	if get == nil || get["security"] == nil {
		t.Fatal("GET /api/v1/workspaces/{tenantID}/wallet must be documented with bearer security")
	}
	responses, _ := get["responses"].(map[string]any)
	for _, code := range []string{"200", "401", "403", "503"} {
		if responses[code] == nil {
			t.Errorf("response %s is not documented", code)
		}
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	data := schemas["WalletEnvelope"].(map[string]any)["properties"].(map[string]any)["data"].(map[string]any)
	props, _ := data["properties"].(map[string]any)
	for _, k := range []string{"live_minutes", "photo_units", "video_units"} {
		if props[k] == nil {
			t.Errorf("data.%s is not documented", k)
		}
	}
	balance := schemas["WalletBalance"].(map[string]any)["properties"].(map[string]any)
	for _, k := range []string{"remaining", "nearest_expires_at", "lots"} {
		if balance[k] == nil {
			t.Errorf("WalletBalance.%s is not documented", k)
		}
	}
	// no 'credit' in the wallet operation or its schemas
	for name, v := range map[string]any{"operation": get, "WalletEnvelope": schemas["WalletEnvelope"], "WalletBalance": schemas["WalletBalance"]} {
		if strings.Contains(strings.ToLower(fmt.Sprint(v)), "credit") {
			t.Errorf("%s mentions credit", name)
		}
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "cmd", "customer-service", "internal", "delivery", "http", "wallet_view.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"/api/v1/workspaces/{tenantID}/wallet"`) || !strings.Contains(string(src), `r.Get("/", h.walletView)`) {
		t.Error("the router does not serve the documented route")
	}
	if strings.Contains(strings.ToLower(string(src)), "credit") {
		t.Error("wallet_view.go must not use the word credit")
	}
}
