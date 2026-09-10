package architecture_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStreamServiceDoesNotCallAIRuntimeDirectly(t *testing.T) {
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not resolve test file path")
	}

	streamServiceRoot := filepath.Clean(filepath.Join(filepath.Dir(currentFile), "..", ".."))
	forbidden := map[string]string{
		"AI_RUNTIME_BASE_URL":                       "AI Runtime base URL belongs in ai-connector-service",
		"AI_RUNTIME_API_KEY":                        "AI Runtime credentials must not be loaded by stream-service",
		"SubmitGenerationRequest":                   "generation submissions must go through Module 6",
		"SubmitLiveInput":                           "live AI input submissions must go through Module 6",
		"NewHTTPAIRuntimeClient":                    "AI Runtime HTTP clients are owned by ai-connector-service",
		"/v1/generation/jobs":                       "generation API calls must not be made by stream-service",
		"/v1/sessions/":                             "live AI session API calls must not be made by stream-service",
		"cmd/ai-connector-service/internal/usecase": "stream-service must not import ai-connector internals",
		"cmd/ai-connector-service/internal/domain":  "stream-service must not import ai-connector internals",
	}

	err := filepath.WalkDir(streamServiceRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		contentBytes, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		content := string(contentBytes)
		for token, reason := range forbidden {
			if strings.Contains(content, token) {
				rel, relErr := filepath.Rel(streamServiceRoot, path)
				if relErr != nil {
					rel = path
				}
				t.Errorf("forbidden AI Runtime boundary token %q found in %s: %s", token, rel, reason)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan stream-service source: %v", err)
	}
}
