package usecase

import (
	"os"
	"path/filepath"
	"testing"

	yaml "go.yaml.in/yaml/v2"
)

func TestBudgetOpenAPIContractIsValidYAML(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "docs", "openapi", "livento-local.openapi.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read OpenAPI contract: %v", err)
	}
	var document struct {
		OpenAPI string         `yaml:"openapi"`
		Paths   map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(content, &document); err != nil {
		t.Fatalf("parse OpenAPI YAML: %v", err)
	}
	if document.OpenAPI != "3.0.3" {
		t.Fatalf("OpenAPI version = %q", document.OpenAPI)
	}
	requiredPaths := []string{
		"/api/v1/workspaces/{tenantID}/budget/summary",
		"/api/v1/workspaces/{tenantID}/budget/policy",
		"/internal/v1/budget/evaluate",
		"/internal/v1/budget/reservations/{requestID}/release",
	}
	for _, path := range requiredPaths {
		if _, ok := document.Paths[path]; !ok {
			t.Fatalf("OpenAPI contract missing path %q", path)
		}
	}
}
