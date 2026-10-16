package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProductionReleaseScriptsTrackStudioSchemaAndSecrets(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	migrations := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Invoke-LiventoMigrations.ps1"))
	for _, required := range []string{
		"[int]$TargetVersion = 34",
		"foreach ($version in 20..34)",
		"expected version $TargetVersion",
	} {
		if !strings.Contains(migrations, required) {
			t.Errorf("migration release script is missing %q", required)
		}
	}

	initializer := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Initialize-LiventoSecrets.ps1"))
	for _, required := range []string{
		"[string]$KmsKeyId",
		"-KmsKeyId is required with -Apply",
		"--key-id",
		"ai-connector-service/AI_RUNTIME_MEDIA_SECRET",
		"stream-service/AI_CONNECTOR_INTERNAL_SECRET",
		"stream-service/STUDIO_LAYOUT_SIGNING_SECRET",
	} {
		if !strings.Contains(initializer, required) {
			t.Errorf("secret initializer is missing %q", required)
		}
	}
	if strings.Count(initializer, "Value = $aiRuntimeMediaSecret") != 2 {
		t.Error("AI runtime media bridge secret must be generated once and injected into exactly two service parameters")
	}

	for _, scriptName := range []string{
		"Initialize-LiventoDataPlaneSecrets.ps1",
		"Set-LiventoExternalSecret.ps1",
	} {
		script := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", scriptName))
		for _, required := range []string{"KmsKeyId", "--key-id"} {
			if !strings.Contains(script, required) {
				t.Errorf("%s must write secrets with the platform KMS key; missing %q", scriptName, required)
			}
		}
	}

	readiness := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Test-LiventoProductionReadiness.ps1"))
	for _, required := range []string{
		"foreach ($version in 20..34)",
		"AI_RUNTIME_ADMIN_TOKEN",
		"AI_RUNTIME_MEDIA_SECRET",
		"AI_CONNECTOR_INTERNAL_SECRET",
		"STUDIO_LAYOUT_SIGNING_SECRET",
		"LIVEKIT_API_KEY",
	} {
		if !strings.Contains(readiness, required) {
			t.Errorf("production readiness gate is missing %q", required)
		}
	}
	freePreviewMigrations := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "free-preview", "Invoke-LiventoNeonMigrations.ps1"))
	if !strings.Contains(freePreviewMigrations, "[int]$TargetVersion = 34") {
		t.Error("free-preview Neon migration gate must target schema version 34")
	}

	for _, relativePath := range []string{
		".env.example",
		"docker-compose.yaml",
		filepath.Join("deployments", "free-preview", ".env.example"),
		filepath.Join("deployments", "free-preview", "compose.yaml"),
		filepath.Join("deployments", "k8s", "configmap.yaml"),
	} {
		content := readContractFile(t, filepath.Join(repositoryRoot, relativePath))
		for _, required := range []string{
			"TTS_VOICE_OPERATION_LEASE",
			"TTS_VOICE_RECONCILE_INTERVAL",
			"TTS_VOICE_RECONCILE_BATCH_SIZE",
			"TTS_VOICE_RECONCILE_MAX_ATTEMPTS",
			"TWITCH_EVENTSUB_MANAGER_ENABLED",
			"TWITCH_EVENTSUB_LEASE_DURATION",
			"TWITCH_EVENTSUB_PENDING_CHECK",
		} {
			if !strings.Contains(content, required) {
				t.Errorf("%s is missing %q", relativePath, required)
			}
		}
	}
	for _, migration := range []string{
		"000031_ai_tts_voice_profile_reconciliation.up.sql",
		"000031_ai_tts_voice_profile_reconciliation.down.sql",
		"000032_platform_comment_relay_grants.up.sql",
		"000032_platform_comment_relay_grants.down.sql",
		"000033_platform_webhook_durable_processing.up.sql",
		"000033_platform_webhook_durable_processing.down.sql",
		"000034_twitch_eventsub_live_binding.up.sql",
		"000034_twitch_eventsub_live_binding.down.sql",
	} {
		if _, err := os.Stat(filepath.Join(repositoryRoot, "migrations", migration)); err != nil {
			t.Errorf("required TTS voice reconciliation migration is missing: %s: %v", migration, err)
		}
	}

	if _, err := os.Stat(filepath.Join(repositoryRoot, "cmd", "stream-service", "tools", "studio-production-e2e", "main.go")); err != nil {
		t.Fatalf("Studio production E2E tool is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repositoryRoot, "docs", "runbooks", "studio-production-e2e.md")); err != nil {
		t.Fatalf("Studio production E2E runbook is missing: %v", err)
	}
	studioToolRoot := filepath.Join(repositoryRoot, "cmd", "stream-service", "tools", "studio-production-e2e")
	studioRunner := readContractFile(t, filepath.Join(studioToolRoot, "runner.go"))
	if !strings.Contains(studioRunner, "VerifyCommentSpeech(") {
		t.Error("Studio production E2E runner must verify a viewer comment through completed speech")
	}
	studioSpeechCanary := readContractFile(t, filepath.Join(studioToolRoot, "speech_canary.go"))
	for _, required := range []string{
		`"viewer.comment"`,
		"speechFinishedEvent",
		"speechFailedEvent",
		"terminalFailureEvent",
		`query.Set("replay", "false")`,
		"answer_fact",
		"answer_cluster",
	} {
		if !strings.Contains(studioSpeechCanary, required) {
			t.Errorf("Studio comment-to-speech canary is missing fail-closed contract %q", required)
		}
	}
	studioWrapper := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Invoke-LiventoStudioE2E.ps1"))
	if !strings.Contains(studioWrapper, "-speech-timeout=") {
		t.Error("Studio production E2E wrapper must forward its bounded speech timeout")
	}
	studioRunbook := readContractFile(t, filepath.Join(repositoryRoot, "docs", "runbooks", "studio-production-e2e.md"))
	if !strings.Contains(studioRunbook, "comment-to-speech") {
		t.Error("Studio production E2E runbook must document the comment-to-speech release gate")
	}
}

func TestCommentRelayCapabilityIsRoutedAndNeverPersistedInPlaintext(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	migration := readContractFile(t, filepath.Join(repositoryRoot, "migrations", "000032_platform_comment_relay_grants.up.sql"))
	for _, required := range []string{
		"token_hash CHAR(64) NOT NULL",
		"platform_comment_relay_grants_token_hash_unique UNIQUE (token_hash)",
		"FOREIGN KEY (tenant_id, session_id)",
		"ENABLE ROW LEVEL SECURITY",
	} {
		if !strings.Contains(migration, required) {
			t.Errorf("comment relay migration is missing %q", required)
		}
	}
	for _, forbidden := range []string{"raw_token", "access_token", "secret TEXT"} {
		if strings.Contains(migration, forbidden) {
			t.Errorf("comment relay migration persists a forbidden plaintext field %q", forbidden)
		}
	}

	for _, relativePath := range []string{
		filepath.Join("deployments", "nginx", "nginx.conf"),
		filepath.Join("deployments", "free-preview", "gateway.conf"),
	} {
		routing := readContractFile(t, filepath.Join(repositoryRoot, relativePath))
		for _, required := range []string{"^/api/v1/comment-relay", "/comment-relay(?:/|$)", "platform_connector_service"} {
			if !strings.Contains(routing, required) {
				t.Errorf("%s is missing comment relay route %q", relativePath, required)
			}
		}
	}

	ecsRoutes := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-services", "locals.tf"))
	for _, required := range []string{
		`comment_relay = {`,
		`service = "platform-connector-service", priority = 129`,
		`^/api/v1/workspaces/[^/]+/streams/[^/]+/comment-relay`,
	} {
		if !strings.Contains(ecsRoutes, required) {
			t.Errorf("ECS routing is missing %q", required)
		}
	}

	for _, relativePath := range []string{
		".env.example",
		"docker-compose.yaml",
		filepath.Join("deployments", "free-preview", ".env.example"),
		filepath.Join("deployments", "free-preview", "compose.yaml"),
		filepath.Join("deployments", "k8s", "configmap.yaml"),
		filepath.Join("infrastructure", "environments", "production", "main.tf"),
	} {
		configuration := readContractFile(t, filepath.Join(repositoryRoot, relativePath))
		for _, required := range []string{
			"COMMENT_RELAY_DEFAULT_TTL",
			"COMMENT_RELAY_MAX_TTL",
			"COMMENT_RELAY_MAX_ACTIVE_GRANTS",
			"COMMENT_RELAY_RATE_LIMIT_PER_SECOND",
			"COMMENT_RELAY_RATE_LIMIT_PER_MINUTE",
		} {
			if !strings.Contains(configuration, required) {
				t.Errorf("%s is missing %q", relativePath, required)
			}
		}
	}
}

func TestCommentRelayReleaseProbeIsFailClosedAndSecretSafe(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	toolRoot := filepath.Join(repositoryRoot, "cmd", "platform-connector-service", "tools", "comment-relay-canary")

	config := readContractFile(t, filepath.Join(toolRoot, "config.go"))
	for _, required := range []string{
		`remoteConfirmation     = "RUN_COMMENT_RELAY_CANARY"`,
		`productionConfirmation = "I_ACCEPT_COMMENT_RELAY_PRODUCTION_CANARY"`,
		`production target requires -allow-production`,
		`production canary is capped at 10 messages and 5 requests per second`,
		`target-rps must be between 1 and 20`,
		`remote API URL must use HTTPS`,
	} {
		if !strings.Contains(config, required) {
			t.Errorf("comment relay probe config is missing fail-closed guard %q", required)
		}
	}

	client := readContractFile(t, filepath.Join(toolRoot, "client.go"))
	for _, required := range []string{
		`&http.Client{Timeout: timeout}`,
		`io.LimitReader(resp.Body, maxProbeResponseBytes+1)`,
		`Cache-Control`,
		`Pragma`,
	} {
		if !strings.Contains(client, required) {
			t.Errorf("comment relay probe client is missing %q", required)
		}
	}

	runner := readContractFile(t, filepath.Join(toolRoot, "runner.go"))
	for _, required := range []string{
		`context.WithTimeout(context.Background(), config.RequestTimeout)`,
		`cleanup relay grant`,
		`Duplicate external message ID is replay-safe`,
		`COMMENT_RELAY_UNAUTHORIZED`,
	} {
		if !strings.Contains(runner, required) {
			t.Errorf("comment relay probe runner is missing %q", required)
		}
	}

	wrapper := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Invoke-LiventoCommentRelayCanary.ps1"))
	for _, required := range []string{
		`Read-Host "Enter an owner/admin token for the dedicated release-test workspace" -AsSecureString`,
		`ZeroFreeBSTR`,
		`The Baseline profile is intentionally disabled for production`,
		`LIVENTO_COMMENT_RELAY_PRODUCTION_CONFIRM`,
	} {
		if !strings.Contains(wrapper, required) {
			t.Errorf("comment relay canary wrapper is missing %q", required)
		}
	}

	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	var workflowDocument map[string]any
	if err := yaml.Unmarshal([]byte(workflow), &workflowDocument); err != nil {
		t.Fatalf("CI workflow YAML is invalid: %v", err)
	}
	planStart := strings.Index(workflow, "Validate comment relay canary plan without network mutation")
	if planStart < 0 {
		t.Fatal("CI is missing the non-mutating comment relay probe plan")
	}
	planEnd := strings.Index(workflow[planStart:], "\n  build:")
	if planEnd < 0 {
		t.Fatal("could not isolate the CI release probe plan")
	}
	plan := workflow[planStart : planStart+planEnd]
	if strings.Contains(plan, "-Execute") {
		t.Error("CI release probe plan must not execute or mutate a remote environment")
	}

	if _, err := os.Stat(filepath.Join(repositoryRoot, "docs", "runbooks", "comment-relay-canary.md")); err != nil {
		t.Fatalf("comment relay canary runbook is missing: %v", err)
	}
	gitignore := readContractFile(t, filepath.Join(repositoryRoot, ".gitignore"))
	for _, required := range []string{
		"!docs/runbooks/studio-production-e2e.md",
		"!docs/runbooks/comment-relay-canary.md",
	} {
		if !strings.Contains(gitignore, required) {
			t.Errorf("release runbook must survive a clean checkout; .gitignore is missing %q", required)
		}
	}
}

func TestCanonicalTerraformRootIsolatesStagingWithoutDuplicatingTheStack(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	root := filepath.Join(repositoryRoot, "infrastructure", "environments", "production")

	variables := readContractFile(t, filepath.Join(root, "variables.tf"))
	for _, required := range []string{
		`variable "deployment_environment"`,
		`contains(["production", "staging"], var.deployment_environment)`,
		`public_api_url must be an HTTPS origin without a path`,
		`frontend_origins must contain one or more HTTPS origins`,
	} {
		if !strings.Contains(variables, required) {
			t.Errorf("canonical Terraform variables are missing environment guard %q", required)
		}
	}

	main := readContractFile(t, filepath.Join(root, "main.tf"))
	for _, required := range []string{
		`Environment = var.deployment_environment`,
		`ssm_environment_segment = var.deployment_environment == "production" ? "prod" : var.deployment_environment`,
		`ssm_prefix              = "/${var.project_name}/${local.ssm_environment_segment}"`,
		`environment                          = var.deployment_environment`,
		`environment              = var.deployment_environment`,
		`environment                     = var.deployment_environment`,
		`parameter_prefix = "${local.ssm_prefix}/data-node"`,
		`check "deployment_environment_boundaries"`,
		`Staging must not reuse a production API, web URL or browser origin.`,
	} {
		if !strings.Contains(main, required) {
			t.Errorf("canonical Terraform root is missing isolation contract %q", required)
		}
	}
	if strings.Contains(main, "/livento/prod/") {
		t.Error("canonical Terraform root must derive every SSM path from the selected environment")
	}

	dataNodeVariables := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "secure-data-node", "variables.tf"))
	dataNodeCompute := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "secure-data-node", "compute.tf"))
	if !strings.Contains(dataNodeVariables, `variable "parameter_prefix"`) || !strings.Contains(dataNodeCompute, `${var.parameter_prefix}`) {
		t.Error("secure data-node bootstrap must consume an environment-scoped SSM prefix")
	}
	if strings.Contains(dataNodeCompute, "/livento/prod/data-node") {
		t.Error("secure data-node bootstrap must not be hard-wired to production secrets")
	}

	ecsRouting := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-services", "routing.tf"))
	if !strings.Contains(ecsRouting, `var.environment == "production"`) || !strings.Contains(ecsRouting, `${var.project_name}-${var.environment}-`) {
		t.Error("staging target groups must be environment-scoped while production names remain backward-compatible")
	}
	ecsEnvironment := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-services", "locals.tf"))
	if !strings.Contains(ecsEnvironment, `APP_ENV                        = "production"`) || !strings.Contains(ecsEnvironment, `OTEL_DEPLOYMENT_ENVIRONMENT    = var.environment`) {
		t.Error("staging must keep production security mode while separating observability environment identity")
	}

	stagingVariables := readContractFile(t, filepath.Join(root, "staging.tfvars.example"))
	for _, required := range []string{
		`deployment_environment = "staging"`,
		`https://api-staging.livento.me`,
		`https://staging.livento.me`,
		`vpc_cidr = "10.52.0.0/16"`,
		`deploy_services                  = false`,
		`CostCenter = "livento-staging"`,
	} {
		if !strings.Contains(stagingVariables, required) {
			t.Errorf("staging variable example is missing %q", required)
		}
	}
	if strings.Contains(stagingVariables, "https://api.livento.me\"") || strings.Contains(stagingVariables, "https://livento.me\"") {
		t.Error("staging variable example must not reuse production public endpoints")
	}

	stagingBackend := readContractFile(t, filepath.Join(root, "staging.backend.hcl.example"))
	productionBackend := readContractFile(t, filepath.Join(root, "backend.hcl.example"))
	if !strings.Contains(stagingBackend, `key        = "livento/staging/core.tfstate"`) {
		t.Error("staging must use a dedicated remote state key")
	}
	if !strings.Contains(productionBackend, `key        = "livento/production/core.tfstate"`) || stagingBackend == productionBackend {
		t.Error("production and staging backend examples must remain distinct")
	}

	if _, err := os.Stat(filepath.Join(repositoryRoot, "docs", "runbooks", "aws-staging.md")); err != nil {
		t.Fatalf("AWS staging runbook is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repositoryRoot, "docs", "adr", "0007-canonical-terraform-environment-root.md")); err != nil {
		t.Fatalf("canonical Terraform environment ADR is missing: %v", err)
	}
	gitignore := readContractFile(t, filepath.Join(repositoryRoot, ".gitignore"))
	for _, required := range []string{
		"!docs/runbooks/aws-staging.md",
		"!docs/adr/0007-canonical-terraform-environment-root.md",
	} {
		if !strings.Contains(gitignore, required) {
			t.Errorf("staging architecture documentation must survive a clean checkout; .gitignore is missing %q", required)
		}
	}
	for _, required := range []string{"**/.terraform-data/", "**/backend.hcl", "**/*.backend.hcl"} {
		if !strings.Contains(gitignore, required) {
			t.Errorf("local Terraform environment data must not be committed; .gitignore is missing %q", required)
		}
	}
}

func readContractFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}

func TestGatewayRoutesLiveCreditSummaryButNeverInternalRoutes(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	// Every prefix-stripping proxy whose upstream registers /internal/ handlers.
	strippedInternalPrefixes := []string{"usage", "ai", "platforms", "sessions", "platform-admin", "auth"}
	found := 0
	for _, relativePath := range []string{
		filepath.Join("deployments", "free-preview", "gateway.conf"),
		filepath.Join("deployments", "be-server", "gateway.conf"),
		filepath.Join("deployments", "nginx", "nginx.conf"),
	} {
		path := filepath.Join(repositoryRoot, relativePath)
		if _, err := os.Stat(path); err != nil {
			continue // be-server bundle lives on a separate branch until it merges
		}
		found++
		conf := regexp.MustCompile(`(?m)^\s*#.*\n`).ReplaceAllString(strings.ReplaceAll(readContractFile(t, path), "\r\n", "\n"), "")
		// Customer routes retain the public path. A trailing slash upstream here
		// would strip the prefix and expose /internal/v1/admin/workspaces/....
		if !regexp.MustCompile(`location /api/v1/customer/ \{\s+limit_req[^;]+;\s+proxy_pass http://customer_service;\s+\}`).MatchString(conf) {
			t.Errorf("%s must preserve the customer prefix to isolate internal owner routes", relativePath)
		}
		summary := regexp.MustCompile(`location ~ \^/api/v1/workspaces/\[\^/\]\+/live-credits/summary\$ \{\s+limit_req zone=api_general burst=40 nodelay;\s+proxy_pass http://usage_service;\s+\}`)
		if !summary.MatchString(conf) {
			t.Errorf("%s does not route the Live Credit summary to usage_service like the budget routes", relativePath)
		}
		if strings.Contains(conf, "live-credits/leases") || strings.Contains(conf, "live-credits/grants") {
			t.Errorf("%s must not expose internal usage-service routes", relativePath)
		}
		if !strings.Contains(conf, `proxy_set_header X-Livento-Internal-Secret "";`) {
			t.Errorf("%s must blank the internal secret header so client requests cannot authenticate internal routes", relativePath)
		}
		if regexp.MustCompile(`proxy_pass\s+[^;]*/internal/`).MatchString(conf) || regexp.MustCompile(`rewrite\s+[^;]*/internal/`).MatchString(conf) {
			t.Errorf("%s must not proxy or rewrite to an /internal/ path", relativePath)
		}
		for _, prefix := range strippedInternalPrefixes {
			deny := regexp.MustCompile(`location \^~ /api/v1/` + regexp.QuoteMeta(prefix) + `/internal/ \{(?:\s+(?:access_log|error_log)[^;{}]*;)*\s+return 404;\s+\}`)
			generic := fmt.Sprintf("location /api/v1/%s/ {", prefix)
			denyAt := -1
			if match := deny.FindStringIndex(conf); match != nil {
				denyAt = match[0]
			}
			genericAt := strings.Index(conf, generic)
			if denyAt < 0 {
				t.Errorf("%s must deny /api/v1/%s/internal/ with a ^~ location returning 404", relativePath, prefix)
			} else if genericAt >= 0 && denyAt > genericAt {
				t.Errorf("%s must declare the /api/v1/%s/internal/ deny before the generic /api/v1/%s/ location", relativePath, prefix, prefix)
			}
		}
		// Every /internal/ mention must be one of the deny locations.
		if strings.Count(conf, "/internal/") != len(strippedInternalPrefixes) {
			t.Errorf("%s mentions /internal/ outside the explicit deny locations", relativePath)
		}
	}
	if found == 0 {
		t.Fatal("no gateway config found")
	}
}

// P0-FB-021: the merchant outcomes and command-audit GETs ride the existing workspace ai-runtime location to
// ai-connector-service (no new location, no /internal exposure).
func TestGatewayRoutesMerchantOutcomesThroughAIRuntimeLocationOnly(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	paths := []string{
		"/api/v1/workspaces/11111111-1111-4111-8111-111111111111/ai-runtime/sessions/s1/outcomes",
		"/api/v1/workspaces/11111111-1111-4111-8111-111111111111/ai-runtime/sessions/s1/execution/commands/c1",
	}
	locationBlock := regexp.MustCompile(`location ~ (\^/api/v1/workspaces/\[\^/\]\+/ai-runtime\(\?:/\|\$\)) \{\s+limit_req zone=api_general burst=40 nodelay;\s+proxy_pass http://ai_connector_service;\s+\}`)
	for _, relativePath := range []string{
		filepath.Join("deployments", "free-preview", "gateway.conf"),
		filepath.Join("deployments", "nginx", "nginx.conf"),
	} {
		conf := regexp.MustCompile(`(?m)^\s*#.*\n`).ReplaceAllString(strings.ReplaceAll(readContractFile(t, filepath.Join(repositoryRoot, relativePath)), "\r\n", "\n"), "")
		block := locationBlock.FindStringSubmatch(conf)
		if block == nil {
			t.Errorf("%s must route the workspace ai-runtime facade to ai_connector_service", relativePath)
			continue
		}
		location := regexp.MustCompile(block[1])
		for _, path := range paths {
			if !location.MatchString(path) {
				t.Errorf("%s does not route %s", relativePath, path)
			}
		}
		if strings.Contains(conf, "/outcomes") || strings.Contains(conf, "execution-terminal") {
			t.Errorf("%s must not add a dedicated outcomes location or expose the internal terminal reader", relativePath)
		}
	}
}
