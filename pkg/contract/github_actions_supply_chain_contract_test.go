package contract

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var immutableActionReference = regexp.MustCompile(`^[^@\s]+@[0-9a-f]{40}$`)

func TestGitHubActionsUseImmutableReviewedReferences(t *testing.T) {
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
			lines := readWorkflowLines(t, workflow)
			for index, line := range lines {
				trimmed := strings.TrimSpace(line)
				if !strings.HasPrefix(trimmed, "uses:") {
					continue
				}

				reference, _, hasReviewComment := strings.Cut(strings.TrimSpace(strings.TrimPrefix(trimmed, "uses:")), " # ")
				if strings.HasPrefix(reference, "./") {
					continue
				}
				if !immutableActionReference.MatchString(reference) {
					t.Errorf("line %d uses a mutable or malformed action reference %q", index+1, reference)
				}
				if !hasReviewComment {
					t.Errorf("line %d must retain a human-readable reviewed version comment", index+1)
				}
				if strings.HasPrefix(reference, "actions/checkout@") && !checkoutDisablesCredentialPersistence(lines, index) {
					t.Errorf("line %d checkout step must set persist-credentials: false", index+1)
				}
			}
		})
	}
}

func TestDependencyUpdatesRemainReviewedAndScoped(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	dependabot := readContractFile(t, filepath.Join(repositoryRoot, ".github", "dependabot.yml"))
	codeowners := readContractFile(t, filepath.Join(repositoryRoot, ".github", "CODEOWNERS"))
	var dependabotDocument yaml.Node
	if err := yaml.Unmarshal([]byte(dependabot), &dependabotDocument); err != nil {
		t.Fatalf("invalid Dependabot YAML: %v", err)
	}

	for _, required := range []string{
		`package-ecosystem: "github-actions"`,
		`package-ecosystem: "gomod"`,
		`package-ecosystem: "docker"`,
		`timezone: "Asia/Ho_Chi_Minh"`,
		`open-pull-requests-limit: 5`,
	} {
		if !strings.Contains(dependabot, required) {
			t.Errorf("Dependabot policy is missing %q", required)
		}
	}
	if strings.Contains(dependabot, "automerge") {
		t.Error("dependency policy must not bypass human review through automerge")
	}

	for _, protectedPath := range []string{"/.github/", "/infrastructure/", "/scripts/production/", "/deployments/"} {
		if !strings.Contains(codeowners, protectedPath+" @YAHsaveme") {
			t.Errorf("CODEOWNERS is missing protection for %s", protectedPath)
		}
	}
}

func readWorkflowLines(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	lines := make([]string, 0, 128)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func checkoutDisablesCredentialPersistence(lines []string, usesLine int) bool {
	for index := usesLine + 1; index < len(lines) && index <= usesLine+8; index++ {
		trimmed := strings.TrimSpace(lines[index])
		if strings.HasPrefix(trimmed, "- name:") || strings.HasPrefix(trimmed, "uses:") {
			break
		}
		if trimmed == "persist-credentials: false" {
			return true
		}
	}
	return false
}
