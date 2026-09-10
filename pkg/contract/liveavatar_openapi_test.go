package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLiveAvatarOpenAPIIsValidYAMLWithResolvableLocalRefs(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "openapi", "liveavatar-integration.openapi.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read LiveAvatar OpenAPI: %v", err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(content, &document); err != nil {
		t.Fatalf("parse LiveAvatar OpenAPI YAML: %v", err)
	}
	if document["openapi"] != "3.0.3" {
		t.Fatalf("openapi = %#v, want 3.0.3", document["openapi"])
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok || len(paths) != 12 {
		t.Fatalf("paths = %d, want 12 LiveAvatar facade paths", len(paths))
	}
	for route, methods := range map[string][]string{
		"/api/v1/workspaces/{tenantID}/live-avatar/voice-profiles/":                 {"get", "post"},
		"/api/v1/workspaces/{tenantID}/live-avatar/voice-profiles/{voiceProfileID}": {"delete"},
	} {
		pathItem, exists := paths[route].(map[string]any)
		if !exists {
			t.Errorf("missing path %s", route)
			continue
		}
		for _, method := range methods {
			if _, exists := pathItem[method]; !exists {
				t.Errorf("missing operation %s %s", strings.ToUpper(method), route)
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
					} else if _, ok := resolveOpenAPIRef(document, ref); !ok {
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
