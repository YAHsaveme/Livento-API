package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAIRuntimeOpenAPIIsValidYAMLWithResolvableLocalRefs(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "openapi", "ai-runtime-integration.openapi.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read AI runtime OpenAPI: %v", err)
	}

	var document map[string]any
	if err := yaml.Unmarshal(content, &document); err != nil {
		t.Fatalf("parse AI runtime OpenAPI YAML: %v", err)
	}
	if document["openapi"] != "3.0.3" {
		t.Fatalf("openapi = %#v, want 3.0.3", document["openapi"])
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok || len(paths) < 10 {
		t.Fatalf("paths = %#v, want complete AI runtime facade", document["paths"])
	}
	for _, requiredPath := range []string{
		"/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/attach",
		"/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/plan/create",
		"/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/catalog/prepare",
		"/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/merchant-preparation",
		"/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/merchant-preparation/bind",
		"/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/prepare-check",
	} {
		if _, exists := paths[requiredPath]; !exists {
			t.Errorf("required AI runtime path %q is missing", requiredPath)
		}
	}
	components, ok := document["components"].(map[string]any)
	if !ok {
		t.Fatal("components are missing")
	}

	var walk func(any, string)
	walk = func(value any, location string) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				childLocation := location + "/" + key
				if key == "$ref" {
					ref, ok := child.(string)
					if !ok || !strings.HasPrefix(ref, "#/") {
						t.Errorf("%s contains unsupported ref %#v", childLocation, child)
						continue
					}
					if _, ok := resolveOpenAPIRef(document, ref); !ok {
						t.Errorf("%s cannot resolve %s", childLocation, ref)
					}
					continue
				}
				walk(child, childLocation)
			}
		case []any:
			for index, child := range typed {
				walk(child, fmt.Sprintf("%s/%d", location, index))
			}
		}
	}
	walk(document, "#")

	if _, ok := components["securitySchemes"]; !ok {
		t.Fatal("securitySchemes are missing")
	}
}

func resolveOpenAPIRef(document map[string]any, ref string) (any, bool) {
	current := any(document)
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}
