package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerraformBootstrapProtectsStateAndScopesGitHubOIDC(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	state := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "state", "main.tf"))
	for _, required := range []string{
		"prevent_destroy = true",
		"object_ownership = \"BucketOwnerEnforced\"",
		"block_public_acls       = true",
		"restrict_public_buckets = true",
		"status = \"Enabled\"",
		"sse_algorithm     = \"aws:kms\"",
		"variable = \"aws:SecureTransport\"",
	} {
		if !strings.Contains(state, required) {
			t.Errorf("Terraform state bootstrap is missing %q", required)
		}
	}

	identityVersions := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "versions.tf"))
	if !strings.Contains(identityVersions, "use_lockfile = true") {
		t.Error("identity stack must use native S3 state locking")
	}
	identity := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "bootstrap", "identity", "main.tf"))
	for _, required := range []string{
		"repo:${local.github_repository_subject}:environment:${var.github_environment}",
		`"%s@%s/%s@%s"`,
		"var.github_owner_id",
		"var.github_repository_id",
		"token.actions.githubusercontent.com:aud",
		"token.actions.githubusercontent.com:sub",
		"values   = [local.github_subject]",
		"resources = local.state_lock_arns",
		"resources = [var.state_kms_key_arn]",
	} {
		if !strings.Contains(identity, required) {
			t.Errorf("Terraform OIDC identity stack is missing %q", required)
		}
	}
	if strings.Contains(identity, "AdministratorAccess") {
		t.Error("GitHub Terraform role must not attach AdministratorAccess")
	}
}

func TestECSTaskRoleModuleSeparatesAgentSecretsFromApplicationPermissions(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	module := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-task-roles", "main.tf"))
	for _, required := range []string{
		"resource \"aws_iam_role\" \"execution\"",
		"AmazonECSTaskExecutionRolePolicy",
		"ssm:GetParameters",
		"secretsmanager:GetSecretValue",
		"kms:ViaService",
		"resource \"aws_iam_role\" \"task\"",
		"policy = var.task_policy_json",
		"xray:PutTelemetryRecords",
		"xray:PutTraceSegments",
	} {
		if !strings.Contains(module, required) {
			t.Errorf("ECS task role module is missing %q", required)
		}
	}
	variables := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-task-roles", "variables.tf"))
	if !strings.Contains(variables, "variable \"enable_xray_write\"") || !strings.Contains(variables, "default     = false") {
		t.Error("ECS X-Ray permissions must be explicit opt-in")
	}
	if _, err := os.Stat(filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-task-roles", ".terraform.lock.hcl")); err != nil {
		t.Errorf("ECS task role module provider lock is missing: %v", err)
	}

	ci, err := os.ReadFile(filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"Terraform Static Validation",
		"hashicorp/setup-terraform@dfe3c3f87815947d99a8997f908cb6525fc44e9e # v4.0.1",
		"terraform_version: \"1.15.9\"",
		"terraform fmt -check -recursive infrastructure",
		"init -backend=false -input=false",
		"infrastructure/modules/aws-mvp-foundation",
		"infrastructure/modules/ecs-services",
		"infrastructure/modules/secure-data-node",
		"bash -n infrastructure/modules/secure-data-node/templates/secure-data-node.sh",
	} {
		if !strings.Contains(string(ci), required) {
			t.Errorf("CI Terraform gate is missing %q", required)
		}
	}
}
