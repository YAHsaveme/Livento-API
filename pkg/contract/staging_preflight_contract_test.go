package contract

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestStagingPreflightIsReadOnlyAndFailClosed(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	preflight := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Test-LiventoStagingPrerequisites.ps1"))

	for _, required := range []string{
		`"livento/staging/core.tfstate"`,
		`"AWS caller is not root"`,
		`"AWS caller uses temporary assumed-role credentials"`,
		`"AWS caller uses the exact staging deployment role"`,
		`"Approved permissions boundary ARN is explicit"`,
		`"Deployment role has a permissions boundary"`,
		`"Deployment role uses the approved permissions boundary"`,
		`"Runtime preflight never accepts example files"`,
		`"Runtime configuration contains no placeholders"`,
		`"Initial staging plan keeps services and data node disabled"`,
		`"OIDC subject uses immutable GitHub owner and repository IDs"`,
		`"acm", "describe-certificate"`,
		`"s3api", "head-bucket"`,
		`"s3api", "get-bucket-versioning"`,
		`"s3api", "get-public-access-block"`,
		`"s3api", "get-bucket-encryption"`,
		`"kms", "describe-key"`,
		`Test-DnsHost -HostName $ApiHost`,
		`Test-DnsHost -HostName $WebHost`,
	} {
		if !strings.Contains(preflight, required) {
			t.Errorf("staging preflight is missing guardrail %q", required)
		}
	}

	lower := strings.ToLower(preflight)
	for _, forbidden := range []string{
		"terraform apply",
		"terraform plan",
		"request-certificate",
		"change-resource-record-sets",
		`"s3api", "put-`,
		`"kms", "create-`,
		`"iam", "create-`,
		`"ssm", "put-parameter"`,
	} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			t.Errorf("staging preflight must remain read-only; found %q", forbidden)
		}
	}

	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	if !strings.Contains(workflow, "Test-LiventoStagingPrerequisites.ps1 -StaticOnly") {
		t.Error("CI must execute the static staging prerequisite contract without AWS access")
	}

	for _, file := range []string{
		filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "staging.backend.hcl.example"),
		filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "staging.tfvars.example"),
	} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("staging identity bootstrap example is missing: %v", err)
		}
	}
}

func TestGitHubTerraformIdentityIsEnvironmentScoped(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	main := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "main.tf"))
	production := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "terraform.tfvars.example"))
	staging := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "staging.tfvars.example"))

	for _, required := range []string{
		`${var.project_name}-github-terraform-${var.github_environment}`,
		`repo:${local.github_repository_subject}:environment:${var.github_environment}`,
		`var.github_owner_id`,
		`var.github_repository_id`,
	} {
		if !strings.Contains(main, required) {
			t.Errorf("GitHub Terraform role is missing environment scope %q", required)
		}
	}
	for _, required := range []string{
		`startswith(prefix, "${var.project_name}/${var.github_environment}/")`,
		`length(var.deployment_policy_arns) == 0 || var.permissions_boundary_arn != null`,
		`precondition {`,
		`"%s@%s/%s@%s"`,
	} {
		if !strings.Contains(main, required) {
			t.Errorf("identity input contract is missing %q", required)
		}
	}
	if !strings.Contains(production, `terraform_state_prefixes = ["livento/production/"]`) {
		t.Error("production OIDC role must not receive the broad livento/ state prefix")
	}
	if !strings.Contains(staging, `terraform_state_prefixes = ["livento/staging/"]`) ||
		!regexp.MustCompile(`(?m)^\s*github_environment\s*=\s*"staging"\s*$`).MatchString(staging) ||
		!strings.Contains(staging, `github_owner_id`) ||
		!strings.Contains(staging, `github_repository_id`) ||
		!regexp.MustCompile(`(?m)^\s*create_github_oidc_provider\s*=\s*false\s*$`).MatchString(staging) {
		t.Error("staging OIDC role must use its own protected environment and exact state prefix")
	}

	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	if !strings.Contains(workflow, `terraform -chdir=infrastructure/bootstrap/identity test`) {
		t.Error("CI must execute the mocked Terraform identity tests")
	}
}
