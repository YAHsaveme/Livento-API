[CmdletBinding()]
param(
    [string]$FrontendOrigin = "https://livento.vercel.app",
    [string]$ApiOrigin = "https://api.livento.me",
    [string]$Region = "ap-northeast-2",
    [switch]$SkipRemote
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$failures = [Collections.Generic.List[string]]::new()

function Add-Check {
    param(
        [Parameter(Mandatory)][string]$Name,
        [Parameter(Mandatory)][bool]$Passed,
        [string]$Detail = ""
    )
    if ($Passed) {
        Write-Host "[PASS] $Name"
    }
    else {
        Write-Host "[FAIL] $Name $Detail"
        $failures.Add($Name)
    }
}

$repositoryRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
foreach ($version in 20..34) {
    $pattern = "{0:D6}_*.up.sql" -f $version
    $present = [bool](Get-ChildItem -LiteralPath (Join-Path $repositoryRoot "migrations") -Filter $pattern -File)
    Add-Check -Name "Migration $version exists" -Passed $present
}

$webhookDurabilityMigration = Get-Content -Raw -Encoding UTF8 `
    (Join-Path $repositoryRoot "migrations\000033_platform_webhook_durable_processing.up.sql")
Add-Check -Name "Signed provider webhook inbox has retry-safe leases and tenant isolation" `
    -Passed (($webhookDurabilityMigration -match "processing_status IN \('pending', 'processing', 'processed', 'failed'\)") -and `
        ($webhookDurabilityMigration -match 'processing_claim_token UUID') -and `
        ($webhookDurabilityMigration -match 'processing_lease_until TIMESTAMP WITH TIME ZONE') -and `
        ($webhookDurabilityMigration -match 'DROP POLICY IF EXISTS platform_webhook_events_tenant_bypass') -and `
        ($webhookDurabilityMigration -match 'platform_webhook_events_tenant_isolation'))

$providerBindingMigration = Get-Content -Raw -Encoding UTF8 `
    (Join-Path $repositoryRoot "migrations\000034_twitch_eventsub_live_binding.up.sql")
Add-Check -Name "Twitch EventSub subscription is server-owned and session-bound" `
    -Passed (($providerBindingMigration -match 'provider_subscription_id VARCHAR\(255\)') -and `
        ($providerBindingMigration -match 'UNIQUE \(platform, provider_subscription_id\)') -and `
        ($providerBindingMigration -match 'idx_platform_live_comment_bindings_twitch_active_connection') -and `
        ($providerBindingMigration -match 'provider_subscription_verified_at IS NOT NULL'))

$envTemplate = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot ".env.example")
$pwaConfig = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "web\landing\vite.config.ts")
$pwaValidator = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "web\landing\tools\validate-pwa.cjs")
$frontendNginx = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "deployments\frontend\nginx.conf")
$ciWorkflow = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot ".github\workflows\ci.yml")
$workflowFiles = Get-ChildItem -LiteralPath (Join-Path $repositoryRoot ".github\workflows") -Filter "*.yml" -File
$immutableActionReferences = $true
foreach ($workflowFile in $workflowFiles) {
    $workflowContent = Get-Content -Raw -Encoding UTF8 $workflowFile.FullName
    foreach ($referenceMatch in [regex]::Matches($workflowContent, '(?m)^\s*uses:\s*([^\s#]+)')) {
        $reference = $referenceMatch.Groups[1].Value
        if ((-not $reference.StartsWith('./')) -and ($reference -notmatch '@[0-9a-f]{40}$')) {
            $immutableActionReferences = $false
        }
    }
}
$dependabotPolicy = Join-Path $repositoryRoot ".github\dependabot.yml"
$codeOwnersPolicy = Join-Path $repositoryRoot ".github\CODEOWNERS"
$dependencyRunbook = Join-Path $repositoryRoot "docs\runbooks\dependency-and-action-updates.md"
$sharedRateLimit = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "pkg\middleware\rate_limit.go")
$sharedRouter = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "pkg\httpserver\router.go")
$aiCompatibilityManifest = Join-Path $repositoryRoot "docs\architecture\ai-runtime-compatibility.json"
$aiCompatibilityProbe = Join-Path $repositoryRoot "scripts\production\Test-LiventoAIRuntimeCompatibility.ps1"
Add-Check -Name "AI Runtime compatibility manifest exists" `
    -Passed (Test-Path -LiteralPath $aiCompatibilityManifest -PathType Leaf)
Add-Check -Name "AI Runtime read-only compatibility probe exists" `
    -Passed (Test-Path -LiteralPath $aiCompatibilityProbe -PathType Leaf)
Add-Check -Name "Installable PWA uses prompt updates and excludes API navigation" `
    -Passed (($pwaConfig -match 'registerType:\s*"prompt"') -and `
        ($pwaConfig -match 'navigateFallbackDenylist:\s*\[/\^\\/api') -and `
        ($pwaConfig -match 'maximumFileSizeToCacheInBytes:\s*3\s*\*\s*1024\s*\*\s*1024') -and `
        ($pwaConfig -match 'skipWaiting:\s*false'))
Add-Check -Name "PWA contract rejects API, media, duplicate and oversized precache" `
    -Passed (($pwaValidator -match 'Precache entries must not be duplicated') -and `
        ($pwaValidator -match 'Large media must not be precached') -and `
        ($pwaValidator -match '!url\.startsWith\("api/"\)') -and `
        ($pwaValidator -match 'precacheBytes\s*<\s*5\s*\*\s*1024\s*\*\s*1024'))
Add-Check -Name "PWA worker and manifest always revalidate at the frontend edge" `
    -Passed (($frontendNginx -match 'location = /sw\.js') -and `
        ($frontendNginx -match 'location = /manifest\.webmanifest') -and `
        ($frontendNginx -match 'no-cache, no-store, must-revalidate'))
Add-Check -Name "CI validates the built PWA artifact" `
    -Passed ($ciWorkflow -match 'npm run test:pwa')
Add-Check -Name "GitHub Actions use immutable commit references" `
    -Passed $immutableActionReferences
Add-Check -Name "Dependency updates require reviewed ownership" `
    -Passed ((Test-Path -LiteralPath $dependabotPolicy -PathType Leaf) -and `
        (Test-Path -LiteralPath $codeOwnersPolicy -PathType Leaf) -and `
        (Test-Path -LiteralPath $dependencyRunbook -PathType Leaf))
Add-Check -Name "Studio 2-4 KOL production E2E tool exists" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "cmd\stream-service\tools\studio-production-e2e\main.go") -PathType Leaf)
Add-Check -Name "Studio production E2E runbook exists" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "docs\runbooks\studio-production-e2e.md") -PathType Leaf)
$studioE2ERunnerPath = Join-Path $repositoryRoot "cmd\stream-service\tools\studio-production-e2e\runner.go"
$studioE2ESpeechCanaryPath = Join-Path $repositoryRoot "cmd\stream-service\tools\studio-production-e2e\speech_canary.go"
$studioE2EWrapperPath = Join-Path $repositoryRoot "scripts\production\Invoke-LiventoStudioE2E.ps1"
$studioE2ERunner = if (Test-Path -LiteralPath $studioE2ERunnerPath -PathType Leaf) {
    Get-Content -Raw -Encoding UTF8 $studioE2ERunnerPath
}
else {
    ""
}
$studioE2ESpeechCanary = if (Test-Path -LiteralPath $studioE2ESpeechCanaryPath -PathType Leaf) {
    Get-Content -Raw -Encoding UTF8 $studioE2ESpeechCanaryPath
}
else {
    ""
}
$studioE2EWrapper = if (Test-Path -LiteralPath $studioE2EWrapperPath -PathType Leaf) {
    Get-Content -Raw -Encoding UTF8 $studioE2EWrapperPath
}
else {
    ""
}
Add-Check -Name "Studio E2E proves viewer comment through Director to completed speech" `
    -Passed (($studioE2ERunner -match 'VerifyCommentSpeech') -and `
        ($studioE2ESpeechCanary -match 'viewer\.comment') -and `
        ($studioE2ESpeechCanary -match 'coordinator\.speak_finished') -and `
        ($studioE2ESpeechCanary -match 'coordinator\.speak_failed') -and `
        ($studioE2ESpeechCanary -match 'coordinator\.terminal_failure') -and `
        ($studioE2ESpeechCanary -match 'answer_fact') -and `
        ($studioE2ESpeechCanary -match 'answer_cluster') -and `
        ($studioE2EWrapper -match 'speech-timeout='))
Add-Check -Name "Comment relay canary and load probe exists" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "cmd\platform-connector-service\tools\comment-relay-canary\main.go") -PathType Leaf)
Add-Check -Name "Comment relay canary secure wrapper exists" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "scripts\production\Invoke-LiventoCommentRelayCanary.ps1") -PathType Leaf)
Add-Check -Name "Comment relay canary runbook exists" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "docs\runbooks\comment-relay-canary.md") -PathType Leaf)
Add-Check -Name "Secure data-plane SSM smoke automation exists" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "scripts\production\Test-LiventoDataPlane.ps1") -PathType Leaf)
Add-Check -Name "TikTok first-review scope is least privilege" `
    -Passed ($envTemplate -match "(?m)^TIKTOK_SCOPES=user\.info\.basic\r?$")
Add-Check -Name "RTMP allowlist template is fail closed" `
    -Passed ($envTemplate -match "(?m)^BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES=\r?$")
Add-Check -Name "Replica-safe Redis rate limiter is atomic and hashes identities" `
    -Passed (($sharedRateLimit -match "redis\.call\('INCR', KEYS\[1\]\)") -and `
        ($sharedRateLimit -match "redis\.call\('PEXPIRE', KEYS\[1\], ARGV\[1\]\)") -and `
        ($sharedRateLimit -match "redis\.call\('PTTL', KEYS\[1\]\)") -and `
        ($sharedRateLimit -match 'sha256\.Sum256\(\[\]byte\(identity\)\)'))
Add-Check -Name "Production router cannot silently fall back to process-local quota" `
    -Passed (($sharedRouter -match 'store != nil \|\| cfg\.RateLimitFailClosed') -and `
        ($sharedRouter -match 'ExcludedPaths: \[\]string\{"/healthz", "/readyz", "/metrics"\}'))
$sharedRateLimitServicesReady = $true
foreach ($serviceName in @("auth-service", "customer-service", "moderation-service")) {
    $serviceMain = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "cmd\$serviceName\main.go")
    if (($serviceMain -notmatch 'NewRedisRateLimitStore\(redisClient') -or `
        ($serviceMain -notmatch 'NewBaseRouterWithRateLimitStore') -or `
        ($serviceMain -notmatch 'redisClient\.Ping\(')) {
        $sharedRateLimitServicesReady = $false
    }
}
Add-Check -Name "Core API services share Redis quota and expose Redis readiness" `
    -Passed $sharedRateLimitServicesReady
Add-Check -Name "Shared rate-limit architecture is documented" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "docs\architecture\shared-rate-limiting.md") -PathType Leaf)
Add-Check -Name "Shared OpenTelemetry bootstrap is present" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "pkg\observability\tracing.go") -PathType Leaf)
Add-Check -Name "ECS ADOT Collector config is present" `
    -Passed (Test-Path -LiteralPath (Join-Path $repositoryRoot "deployments\observability\aws\ecs-collector.xray.yaml") -PathType Leaf)
$ecsServices = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\ecs-services\services.tf")
Add-Check -Name "ECS node-local ADOT daemon is present" `
    -Passed ($ecsServices -match 'scheduling_strategy\s*=\s*"DAEMON"')
Add-Check -Name "Tracing remains opt-in in the environment template" `
    -Passed ($envTemplate -match "(?m)^OTEL_TRACING_ENABLED=false\r?$")
$ecsRouting = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\ecs-services\routing.tf")
$productionRoot = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\environments\production\main.tf")
$productionVariables = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\environments\production\variables.tf")
$foundationMonitoring = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\aws-mvp-foundation\monitoring.tf")
$serviceMonitoring = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\ecs-services\monitoring.tf")
$recordingIAM = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\ecs-services\recording.tf")
Add-Check -Name "ALB application routes require Cloudflare origin verification" `
    -Passed (($ecsRouting -match 'http_header_name\s*=\s*"X-Livento-Origin-Verify"') -and `
        ($ecsRouting -match 'values\s*=\s*\[var\.cloudflare_origin_verify_token\]'))
Add-Check -Name "Production blocks service deployment without an origin token" `
    -Passed (($productionRoot -match '!var\.deploy_services\s*\|\|\s*can\(regex\("\^\[A-Za-z0-9_\-\]\{43,128\}\$"') -and `
        ($productionVariables -match 'TF_VAR_cloudflare_origin_verify_token') -and `
        ($productionVariables -match '(?s)variable\s+"cloudflare_origin_verify_token".*?sensitive\s*=\s*true'))
Add-Check -Name "Operational alarms publish to an encrypted SNS topic" `
    -Passed (($foundationMonitoring -match 'resource\s+"aws_sns_topic"\s+"incidents"') -and `
        ($foundationMonitoring -match 'kms_master_key_id\s*=\s*aws_kms_key\.platform\.arn') -and `
        ($foundationMonitoring -match 'alarm_actions\s*=\s*\[aws_sns_topic\.incidents\.arn\]') -and `
        ($foundationMonitoring -match 'ok_actions\s*=\s*\[aws_sns_topic\.incidents\.arn\]'))
Add-Check -Name "ECS service availability alarms and dashboard are present" `
    -Passed (($serviceMonitoring -match 'metric_name\s*=\s*"RunningTaskCount"') -and `
        ($serviceMonitoring -match 'namespace\s*=\s*"ECS/ContainerInsights"') -and `
        ($serviceMonitoring -match 'resource\s+"aws_cloudwatch_dashboard"\s+"services"'))
Add-Check -Name "LiveKit recording uses a prefix-scoped cross-account role" `
    -Passed (($recordingIAM -match 'count\s*=\s*var\.enable_livekit_recording_role\s*\?\s*1\s*:\s*0') -and `
        ($recordingIAM -match 'variable\s*=\s*"sts:ExternalId"') -and `
        ($recordingIAM -match 'identifiers\s*=\s*\[var\.livekit_egress_principal_arn\]') -and `
        ($recordingIAM -match '\$\{var\.media_bucket_arn\}/recordings/\*') -and `
        ($recordingIAM -match 'prevent_destroy\s*=\s*true') -and `
        ($recordingIAM -notmatch 'aws_iam_(user|access_key)'))
$dataNodeBootstrap = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\secure-data-node\templates\secure-data-node.sh")
Add-Check -Name "Kafka smoke topic is explicitly provisioned while auto-create remains disabled" `
    -Passed (($dataNodeBootstrap -match '(?m)^\s*livento\.platform\.smoke\r?$') -and `
        ($dataNodeBootstrap -match 'KAFKA_AUTO_CREATE_TOPICS_ENABLE=false'))

$stagingVariables = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\environments\production\staging.tfvars.example")
$stagingBackend = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\environments\production\staging.backend.hcl.example")
$dataNodeCompute = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\secure-data-node\compute.tf")
$dataNodeVariables = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\secure-data-node\variables.tf")
$ecsEnvironment = Get-Content -Raw -Encoding UTF8 (Join-Path $repositoryRoot "infrastructure\modules\ecs-services\locals.tf")
Add-Check -Name "Staging reuses the canonical Terraform root with isolated SSM paths" `
    -Passed (($productionRoot -match 'ssm_prefix\s*=\s*"/\$\{var\.project_name\}/\$\{local\.ssm_environment_segment\}"') -and `
        ($productionRoot -match 'environment\s*=\s*var\.deployment_environment') -and `
        ($productionRoot -notmatch '/livento/prod/'))
Add-Check -Name "Staging uses a dedicated remote state and public trust boundary" `
    -Passed (($stagingBackend -match 'key\s*=\s*"livento/staging/core\.tfstate"') -and `
        ($stagingVariables -match 'deployment_environment\s*=\s*"staging"') -and `
        ($stagingVariables -match 'public_api_url\s*=\s*"https://api-staging\.livento\.me"') -and `
        ($stagingVariables -notmatch '"https://api\.livento\.me"') -and `
        ($stagingVariables -notmatch '"https://livento\.me"'))
Add-Check -Name "Secure data node consumes the selected environment secret prefix" `
    -Passed (($dataNodeVariables -match 'variable\s+"parameter_prefix"') -and `
        ($dataNodeCompute -match '\$\{var\.parameter_prefix\}') -and `
        ($dataNodeCompute -notmatch '/livento/prod/data-node'))
Add-Check -Name "Staging keeps production security mode and distinct telemetry identity" `
    -Passed (($ecsEnvironment -match 'APP_ENV\s*=\s*"production"') -and `
        ($ecsEnvironment -match 'OTEL_DEPLOYMENT_ENVIRONMENT\s*=\s*var\.environment'))
Add-Check -Name "ECS shared quota is enabled and fails closed" `
    -Passed (($ecsEnvironment -match 'RATE_LIMIT_GLOBAL_PER_MINUTE\s*=\s*"300"') -and `
        ($ecsEnvironment -match 'RATE_LIMIT_FAIL_CLOSED\s*=\s*"true"') -and `
        ($ecsEnvironment -match 'RATE_LIMIT_REDIS_PREFIX\s*=\s*"livento:ratelimit"'))
Add-Check -Name "Staging architecture decision and runbook exist" `
    -Passed ((Test-Path -LiteralPath (Join-Path $repositoryRoot "docs\adr\0007-canonical-terraform-environment-root.md") -PathType Leaf) -and `
        (Test-Path -LiteralPath (Join-Path $repositoryRoot "docs\runbooks\aws-staging.md") -PathType Leaf))
$stagingPreflight = Get-Content -Raw -Encoding UTF8 `
    (Join-Path $repositoryRoot "scripts\production\Test-LiventoStagingPrerequisites.ps1")
$stagingPlanWorkflow = Get-Content -Raw -Encoding UTF8 `
    (Join-Path $repositoryRoot ".github\workflows\terraform-staging-plan.yml")
$stagingPlanMaterializer = Get-Content -Raw -Encoding UTF8 `
    (Join-Path $repositoryRoot "scripts\production\New-LiventoStagingPlanConfig.ps1")
$identityBootstrap = Get-Content -Raw -Encoding UTF8 `
    (Join-Path $repositoryRoot "infrastructure\bootstrap\identity\main.tf")
Add-Check -Name "Staging has a read-only fail-closed prerequisite gate" `
    -Passed (($stagingPreflight -match 'AWS caller is not root') -and `
        ($stagingPreflight -match 'AWS caller uses temporary assumed-role credentials') -and `
        ($stagingPreflight -match 'AWS caller uses the exact staging deployment role') -and `
        ($stagingPreflight -match 'Deployment role has a permissions boundary') -and `
        ($stagingPreflight -match 'Deployment role uses the approved permissions boundary') -and `
        ($stagingPreflight -match 'livento/staging/core\.tfstate') -and `
        ($ciWorkflow -match 'Test-LiventoStagingPrerequisites\.ps1 -StaticOnly'))
Add-Check -Name "GitHub OIDC identities and state access are environment-scoped" `
    -Passed (($identityBootstrap -match '\$\{var\.project_name\}-github-terraform-\$\{var\.github_environment\}') -and `
        ($identityBootstrap -match 'github_repository_subject\s*=\s*format\(') -and `
        ($identityBootstrap -match 'var\.github_owner_id') -and `
        ($identityBootstrap -match 'var\.github_repository_id') -and `
        ($identityBootstrap -match 'startswith\(prefix, "\$\{var\.project_name\}/\$\{var\.github_environment\}/"\)') -and `
        ($identityBootstrap -match 'length\(var\.deployment_policy_arns\) == 0 \|\| var\.permissions_boundary_arn != null') -and `
        ($ciWorkflow -match 'terraform -chdir=infrastructure/bootstrap/identity test'))
Add-Check -Name "Staging workflow is protected, plan-only and leaves no saved plan" `
    -Passed (($stagingPlanWorkflow -match '(?s)environment:\s+name:\s+staging') -and `
        ($stagingPlanWorkflow -match 'allowed-account-ids:') -and `
        ($stagingPlanWorkflow -match 'Test-LiventoStagingPrerequisites\.ps1') -and `
        ($stagingPlanWorkflow -match 'Saved plan: not retained') -and `
        ($stagingPlanWorkflow -notmatch 'terraform apply') -and `
        ($stagingPlanWorkflow -notmatch 'actions/upload-artifact'))
Add-Check -Name "Staging plan config generator writes non-secret ephemeral inputs" `
    -Passed (($stagingPlanMaterializer -match 'containsSecretMaterial = \$false') -and `
        ($stagingPlanMaterializer -match 'Refusing to overwrite existing staging plan configuration') -and `
        ($stagingPlanMaterializer -match 'must not embed AWS credentials or a profile'))

$diffCheck = & git -c core.safecrlf=false -C $repositoryRoot diff --check 2>$null
$diffCheckPassed = $LASTEXITCODE -eq 0
Add-Check -Name "Git diff has no whitespace errors" -Passed $diffCheckPassed -Detail ($diffCheck | Out-String)

if (-not $SkipRemote) {
    try {
        $identityRaw = & aws sts get-caller-identity --output json 2>&1
        $identity = $identityRaw | ConvertFrom-Json
        Add-Check -Name "AWS uses a non-root identity" -Passed (-not ([string]$identity.Arn -match ":root$"))
    }
    catch {
        Add-Check -Name "AWS identity is available" -Passed $false -Detail $_.Exception.Message
    }

    try {
        $dns = Resolve-DnsName ([Uri]$ApiOrigin).Host -Type A -ErrorAction Stop
        Add-Check -Name "API DNS resolves" -Passed ([bool]$dns)
    }
    catch {
        Add-Check -Name "API DNS resolves" -Passed $false -Detail $_.Exception.Message
    }

    $publicUrls = @(
        "$FrontendOrigin/san-pham",
        "$FrontendOrigin/dieu-khoan",
        "$FrontendOrigin/bao-mat",
        "$FrontendOrigin/tiktok/oauth/callback",
        "$FrontendOrigin/platforms/oauth/callback",
        "$ApiOrigin/healthz"
    )
    foreach ($url in $publicUrls) {
        if (Get-Command node -ErrorAction SilentlyContinue) {
            $probe = "fetch(process.argv[1],{redirect:'follow',signal:AbortSignal.timeout(20000)}).then(r=>{console.log(r.status);process.exitCode=(r.status>=200&&r.status<400)?0:1}).catch(e=>{console.log(e.message);process.exitCode=2})"
            $previousErrorActionPreference = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            $statusOutput = & node -e $probe $url 2>&1
            $urlPassed = $LASTEXITCODE -eq 0
            $ErrorActionPreference = $previousErrorActionPreference
            Add-Check -Name "HTTPS $url" -Passed $urlPassed -Detail (($statusOutput | Out-String).Trim())
        }
        else {
            try {
                $response = Invoke-WebRequest -Uri $url -Method Get -MaximumRedirection 3 -TimeoutSec 20
                Add-Check -Name "HTTPS $url" -Passed ($response.StatusCode -ge 200 -and $response.StatusCode -lt 400)
            }
            catch {
                Add-Check -Name "HTTPS $url" -Passed $false -Detail $_.Exception.Message
            }
        }
    }

    $requiredParameters = @(
        "/livento/prod/shared/DATABASE_URL",
        "/livento/prod/shared/DATABASE_TLS_CA_PEM",
        "/livento/prod/shared/JWT_SECRET",
        "/livento/prod/shared/CSRF_KEY",
        "/livento/prod/shared/OTEL_COLLECTOR_CONFIG",
        "/livento/prod/shared/REDIS_URL",
        "/livento/prod/shared/KAFKA_BROKERS",
        "/livento/prod/shared/CLICKHOUSE_DSN",
        "/livento/prod/data-node/TLS_CA_PEM",
        "/livento/prod/data-node/TLS_CERT_PEM",
        "/livento/prod/data-node/TLS_KEY_PEM",
        "/livento/prod/data-node/REDIS_PASSWORD",
        "/livento/prod/data-node/KAFKA_SASL_USERNAME",
        "/livento/prod/data-node/KAFKA_SASL_PASSWORD",
        "/livento/prod/data-node/KAFKA_CLUSTER_ID",
        "/livento/prod/data-node/KAFKA_KEYSTORE_PASSWORD",
        "/livento/prod/data-node/CLICKHOUSE_USER",
        "/livento/prod/data-node/CLICKHOUSE_PASSWORD",
        "/livento/prod/ai-connector-service/AI_RUNTIME_VIEWER_TOKEN",
        "/livento/prod/ai-connector-service/AI_RUNTIME_ADMIN_TOKEN",
        "/livento/prod/ai-connector-service/AI_RUNTIME_OPERATOR_SECRET",
        "/livento/prod/ai-connector-service/AI_RUNTIME_MEDIA_SECRET",
        "/livento/prod/ai-connector-service/BUDGET_INTERNAL_SECRET",
        "/livento/prod/stream-service/AI_CONNECTOR_INTERNAL_SECRET",
        "/livento/prod/stream-service/STUDIO_LAYOUT_SIGNING_SECRET",
        "/livento/prod/stream-service/LIVEKIT_API_KEY",
        "/livento/prod/stream-service/LIVEKIT_API_SECRET",
        "/livento/prod/stream-service/STREAM_AI_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/PLATFORM_TOKEN_ENCRYPTION_KEY",
        "/livento/prod/platform-connector-service/PLATFORM_CONNECTOR_INTERNAL_SECRET",
        "/livento/prod/platform-connector-service/PLATFORM_OAUTH_STATE_SECRET",
        "/livento/prod/platform-connector-service/FACEBOOK_WEBHOOK_VERIFY_TOKEN",
        "/livento/prod/platform-connector-service/INSTAGRAM_WEBHOOK_VERIFY_TOKEN",
        "/livento/prod/platform-connector-service/YOUTUBE_WEBHOOK_VERIFY_TOKEN",
        "/livento/prod/platform-connector-service/YOUTUBE_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/TWITCH_EVENTSUB_SECRET",
        "/livento/prod/platform-connector-service/SHOPEE_PUSH_SECRET",
        "/livento/prod/platform-connector-service/LAZADA_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/ZALO_OA_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/X_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/LINKEDIN_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/KICK_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/CUSTOM_PLATFORM_WEBHOOK_SECRET",
        "/livento/prod/platform-connector-service/TIKTOK_CLIENT_KEY",
        "/livento/prod/platform-connector-service/TIKTOK_CLIENT_SECRET",
        "/livento/prod/platform-connector-service/TIKTOK_OAUTH_STATE_SECRET"
        "/livento/prod/platform-connector-service/TIKTOK_WEBHOOK_VERIFY_TOKEN"
    )
    foreach ($parameterName in $requiredParameters) {
        $previousErrorActionPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        & aws ssm get-parameter --region $Region --name $parameterName --query "Parameter.Name" --output text 1>$null 2>$null
        $parameterExists = $LASTEXITCODE -eq 0
        $ErrorActionPreference = $previousErrorActionPreference
        Add-Check -Name "SSM parameter exists: $parameterName" -Passed $parameterExists
    }
}

if ($failures.Count -gt 0) {
    Write-Host ""
    Write-Host "Production readiness failed with $($failures.Count) blocking check(s)."
    exit 1
}

Write-Host ""
Write-Host "All selected production readiness checks passed."
