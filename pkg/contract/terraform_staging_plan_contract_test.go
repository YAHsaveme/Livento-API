package contract

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTerraformStagingPlanWorkflowIsGatedAndPlanOnly(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "terraform-staging-plan.yml"))

	for _, required := range []string{
		"workflow_dispatch:",
		`name: staging`,
		`id-token: write`,
		`persist-credentials: false`,
		`aws-actions/configure-aws-credentials@e1253824e5c10ff9df46874f81ed3ec929e19cfd`,
		`hashicorp/setup-terraform@dfe3c3f87815947d99a8997f908cb6525fc44e9e`,
		`terraform_version: 1.15.9`,
		`allowed-account-ids:`,
		`unset-current-credentials: true`,
		`New-LiventoStagingPlanConfig.ps1`,
		`Test-LiventoStagingPrerequisites.ps1`,
		`-ExpectedDeploymentRoleName "livento-github-terraform-staging"`,
		`-ExpectedPermissionsBoundaryArn`,
		`-detailed-exitcode`,
		`Saved plan: not retained`,
		`Remove-Item -LiteralPath $resolved -Recurse -Force`,
	} {
		if !strings.Contains(workflow, required) {
			t.Errorf("staging plan workflow is missing guardrail %q", required)
		}
	}

	lower := strings.ToLower(workflow)
	for _, forbidden := range []string{
		"terraform apply",
		"-auto-approve",
		"actions/upload-artifact",
		"aws-access-key-id:",
		"aws-secret-access-key:",
	} {
		if strings.Contains(lower, forbidden) {
			t.Errorf("staging plan workflow must not contain %q", forbidden)
		}
	}
	if strings.Count(workflow, "id-token: write") != 1 {
		t.Error("only the protected staging plan job may mint an OIDC token")
	}
}

func TestStagingPlanConfigMaterializerNeverAcceptsSecrets(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	script := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "New-LiventoStagingPlanConfig.ps1"))

	for _, required := range []string{
		`Refusing to overwrite existing staging plan configuration`,
		`Generated staging plan configuration still contains a placeholder`,
		`must not embed AWS credentials or a profile`,
		`containsSecretMaterial = $false`,
		`[Text.UTF8Encoding]::new($false)`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("staging config materializer is missing control %q", required)
		}
	}

	for _, forbiddenParameter := range []string{
		`[string]$AccessKey`,
		`[string]$SecretKey`,
		`[string]$SessionToken`,
		`[string]$CloudflareOriginVerifyToken`,
		`[string]$LivekitExternalId`,
	} {
		if strings.Contains(script, forbiddenParameter) {
			t.Errorf("materializer must not accept secret input %q", forbiddenParameter)
		}
	}
}

func TestContainerReleasePermissionsAreJobScoped(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "cd.yml"))
	parts := strings.SplitN(workflow, "jobs:", 2)
	if len(parts) != 2 {
		t.Fatal("CD workflow has no jobs section")
	}
	for _, forbidden := range []string{"attestations: write", "artifact-metadata: write", "id-token: write", "packages: write"} {
		if strings.Contains(parts[0], forbidden) {
			t.Errorf("workflow-wide CD permissions must not include %q", forbidden)
		}
	}
	for _, required := range []string{"attestations: write", "artifact-metadata: write", "id-token: write", "packages: write", "persist-credentials: false"} {
		if !strings.Contains(parts[1], required) {
			t.Errorf("image publishing job is missing scoped control %q", required)
		}
	}
}
