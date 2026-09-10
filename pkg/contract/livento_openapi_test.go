package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLiventoOpenAPIIsValidWithStudioAndBroadcastContracts(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "openapi", "livento-local.openapi.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Livento OpenAPI: %v", err)
	}

	var document map[string]any
	if err := yaml.Unmarshal(content, &document); err != nil {
		t.Fatalf("parse Livento OpenAPI YAML: %v", err)
	}
	if document["openapi"] != "3.0.3" {
		t.Fatalf("openapi = %#v, want 3.0.3", document["openapi"])
	}
	info, ok := document["info"].(map[string]any)
	if !ok {
		t.Fatal("info is missing")
	}
	if info["version"] != "0.7.0" {
		t.Fatalf("info.version = %#v, want 0.7.0", info["version"])
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		t.Fatal("paths are missing")
	}
	requiredOperations := map[string][]string{
		"/api/v1/operations/ai-runtime/capabilities":                                            {"get"},
		"/api/v1/operations/ai-runtime/execute":                                                 {"post"},
		"/api/v1/analytics/web-traffic/consent":                                                 {"post"},
		"/api/v1/analytics/web-traffic/events":                                                  {"post"},
		"/api/v1/workspaces/{tenantID}/analytics/web-traffic":                                   {"get"},
		"/api/v1/workspaces/{tenantID}/streams/":                                                {"get", "post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/":                                    {"get", "patch"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/start":                               {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/ready":                               {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/go-live":                             {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/stop":                                {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/complete":                            {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/cancel":                              {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/cast":                                {"get", "put"},
		"/api/v1/workspaces/{tenantID}/platforms/{platform}/oauth/authorize":                    {"post"},
		"/api/v1/workspaces/{tenantID}/platforms/{platform}/oauth/token":                        {"post"},
		"/api/v1/workspaces/{tenantID}/platforms/{platform}/connections":                        {"get"},
		"/api/v1/workspaces/{tenantID}/platforms/{platform}/connections/{connectionID}":         {"delete"},
		"/api/v1/workspaces/{tenantID}/platforms/{platform}/connections/{connectionID}/refresh": {"post"},
		"/api/v1/workspaces/{tenantID}/platforms/broadcast-destinations":                        {"get", "post"},
		"/api/v1/workspaces/{tenantID}/platforms/broadcast-destinations/{destinationID}":        {"delete"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/livekit/egress":                      {"get", "post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/livekit/egress/{egressID}/stop":      {"post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants":                {"get", "post"},
		"/api/v1/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants/{grantID}":      {"delete"},
		"/api/v1/comment-relay/messages":                                                        {"post"},
		"/api/v1/workspaces/{tenantID}/platforms/sessions/{sessionID}/comment-readiness":        {"get"},
	}
	for path, methods := range requiredOperations {
		pathItem, exists := paths[path].(map[string]any)
		if !exists {
			t.Errorf("missing path %s", path)
			continue
		}
		for _, method := range methods {
			if _, exists := pathItem[method]; !exists {
				t.Errorf("missing operation %s %s", strings.ToUpper(method), path)
			}
		}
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
}
