package contract

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGitHubWorkflowsAreValidYAML(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	workflows, err := filepath.Glob(filepath.Join(repositoryRoot, ".github", "workflows", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(workflows) == 0 {
		t.Fatal("no GitHub workflows found")
	}
	for _, workflow := range workflows {
		t.Run(filepath.Base(workflow), func(t *testing.T) {
			raw, err := os.ReadFile(workflow)
			if err != nil {
				t.Fatal(err)
			}
			var document yaml.Node
			if err := yaml.Unmarshal(raw, &document); err != nil {
				t.Fatalf("invalid workflow YAML: %v", err)
			}
		})
	}
}
