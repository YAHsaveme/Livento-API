[CmdletBinding()]
param(
    [string]$BackendConfig = "",
    [string]$VariableFile = "",
    [string]$ExpectedAccountId = "",
    [string]$ExpectedDeploymentRoleName = "livento-github-terraform-staging",
    [string]$ExpectedPermissionsBoundaryArn = "",
    [string]$ExpectedApplicationRegion = "ap-northeast-2",
    [string]$ExpectedStateRegion = "ap-southeast-1",
    [string]$ApiHost = "api-staging.livento.me",
    [string]$WebHost = "staging.livento.me",
    [switch]$StaticOnly,
    [switch]$SkipDns,
    [ValidateSet("Text", "Json")][string]$OutputFormat = "Text"
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$repositoryRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$terraformRoot = Join-Path $repositoryRoot "infrastructure\environments\production"
$identityRoot = Join-Path $repositoryRoot "infrastructure\bootstrap\identity"
$checks = [Collections.Generic.List[object]]::new()

function Add-Check {
    param(
        [Parameter(Mandatory)][string]$Name,
        [Parameter(Mandatory)][bool]$Passed,
        [string]$Detail = ""
    )

    $checks.Add([pscustomobject]@{
        Name   = $Name
        Passed = $Passed
        Detail = $Detail
    })
}

function Get-HclString {
    param(
        [Parameter(Mandatory)][string]$Content,
        [Parameter(Mandatory)][string]$Name
    )

    $pattern = '(?m)^\s*{0}\s*=\s*"([^"]+)"\s*$' -f [regex]::Escape($Name)
    $match = [regex]::Match($Content, $pattern)
    if (-not $match.Success) { return "" }
    return $match.Groups[1].Value
}

function Test-PlaceholderValue {
    param([Parameter(Mandatory)][string]$Value)
    return $Value -match '(?i)(replace|example|000000000000|123456789012|placeholder)'
}

function Invoke-AwsReadOnly {
    param([Parameter(Mandatory)][string[]]$Arguments)

    $previousPreference = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        $output = & aws @Arguments --no-cli-pager 2>&1
        $exitCode = $LASTEXITCODE
    }
    finally {
        $ErrorActionPreference = $previousPreference
    }
    if ($exitCode -ne 0) {
        throw "AWS read-only command failed: aws $($Arguments[0]) $($Arguments[1])"
    }
    return ($output | Out-String).Trim()
}

function Test-CertificateHost {
    param(
        [Parameter(Mandatory)][string[]]$Names,
        [Parameter(Mandatory)][string]$HostName
    )

    foreach ($name in $Names) {
        if ($name -eq $HostName) { return $true }
        if ($name.StartsWith("*.") -and $HostName.EndsWith($name.Substring(1), [StringComparison]::OrdinalIgnoreCase)) {
            $hostLabels = $HostName.Split('.').Count
            $certificateLabels = $name.Split('.').Count
            if ($hostLabels -eq $certificateLabels) { return $true }
        }
    }
    return $false
}

function Test-DnsHost {
    param([Parameter(Mandatory)][string]$HostName)

    try {
        $answers = Resolve-DnsName $HostName -ErrorAction Stop |
            Where-Object { $_.Type -in @('A', 'AAAA', 'CNAME') }
        Add-Check -Name "DNS resolves: $HostName" -Passed ([bool]$answers)
    }
    catch {
        Add-Check -Name "DNS resolves: $HostName" -Passed $false -Detail "No public A, AAAA or CNAME answer."
    }
}

if ([string]::IsNullOrWhiteSpace($BackendConfig)) {
    $BackendConfig = Join-Path $terraformRoot ($StaticOnly ? "staging.backend.hcl.example" : "staging.backend.hcl")
}
if ([string]::IsNullOrWhiteSpace($VariableFile)) {
    $VariableFile = Join-Path $terraformRoot ($StaticOnly ? "staging.tfvars.example" : "staging.tfvars")
}

$backendExists = Test-Path -LiteralPath $BackendConfig -PathType Leaf
$variablesExist = Test-Path -LiteralPath $VariableFile -PathType Leaf
Add-Check -Name "Staging backend configuration exists" -Passed $backendExists -Detail $BackendConfig
Add-Check -Name "Staging variable file exists" -Passed $variablesExist -Detail $VariableFile

if (-not $backendExists -or -not $variablesExist) {
    $failed = @($checks | Where-Object { -not $_.Passed })
    if ($OutputFormat -eq "Json") {
        [pscustomobject]@{ mode = ($StaticOnly ? "static" : "runtime"); ready = $false; checks = $checks } |
            ConvertTo-Json -Depth 5
    }
    else {
        $checks | ForEach-Object { Write-Host "[$($_.Passed ? 'PASS' : 'FAIL')] $($_.Name) $($_.Detail)" }
    }
    exit 1
}

$backend = Get-Content -Raw -Encoding UTF8 $BackendConfig
$variables = Get-Content -Raw -Encoding UTF8 $VariableFile
$identityMain = Get-Content -Raw -Encoding UTF8 (Join-Path $identityRoot "main.tf")
$identityStaging = Get-Content -Raw -Encoding UTF8 (Join-Path $identityRoot "staging.tfvars.example")

$stateBucket = Get-HclString -Content $backend -Name "bucket"
$stateKey = Get-HclString -Content $backend -Name "key"
$stateRegion = Get-HclString -Content $backend -Name "region"
$stateKmsKeyArn = Get-HclString -Content $backend -Name "kms_key_id"
$applicationRegion = Get-HclString -Content $variables -Name "aws_region"
$deploymentEnvironment = Get-HclString -Content $variables -Name "deployment_environment"
$publicApiUrl = Get-HclString -Content $variables -Name "public_api_url"
$publicWebUrl = Get-HclString -Content $variables -Name "public_web_url"
$certificateArn = Get-HclString -Content $variables -Name "certificate_arn"
$livekitUrl = Get-HclString -Content $variables -Name "livekit_url"
$aiRuntimeUrl = Get-HclString -Content $variables -Name "ai_runtime_base_url"

Add-Check -Name "Backend state key is staging-only" -Passed ($stateKey -eq "livento/staging/core.tfstate") -Detail $stateKey
Add-Check -Name "Backend state region is isolated" -Passed ($stateRegion -eq $ExpectedStateRegion) -Detail $stateRegion
Add-Check -Name "Backend does not embed AWS credentials" `
    -Passed ($backend -notmatch '(?im)^\s*(access_key|secret_key|token|profile)\s*=')
Add-Check -Name "Deployment environment is staging" -Passed ($deploymentEnvironment -eq "staging") -Detail $deploymentEnvironment
Add-Check -Name "Application region is approved" -Passed ($applicationRegion -eq $ExpectedApplicationRegion) -Detail $applicationRegion
Add-Check -Name "Public API is staging-only" -Passed ($publicApiUrl -eq "https://$ApiHost") -Detail $publicApiUrl
Add-Check -Name "Public web origin is staging-only" -Passed ($publicWebUrl -eq "https://$WebHost") -Detail $publicWebUrl
Add-Check -Name "Production hostnames are absent" `
    -Passed (($variables -notmatch '"https://api\.livento\.me"') -and ($variables -notmatch '"https://livento\.me"'))
Add-Check -Name "Initial staging plan keeps services and data node disabled" `
    -Passed (($variables -match '(?m)^\s*deploy_services\s*=\s*false\s*$') -and `
        ($variables -match '(?m)^\s*enable_data_node\s*=\s*false\s*$') -and `
        ($variables -match '(?m)^\s*enable_livekit_recording_role\s*=\s*false\s*$'))
Add-Check -Name "Staging VPC remains isolated" -Passed ($variables -match '(?m)^\s*vpc_cidr\s*=\s*"10\.52\.0\.0/16"\s*$')
Add-Check -Name "OIDC role name is environment-scoped" `
    -Passed ($identityMain -match '\$\{var\.project_name\}-github-terraform-\$\{var\.github_environment\}')
Add-Check -Name "OIDC subject uses immutable GitHub owner and repository IDs" `
    -Passed (($identityMain -match 'github_repository_subject\s*=\s*format\(') -and `
        ($identityMain -match 'var\.github_owner_id') -and `
        ($identityMain -match 'var\.github_repository_id') -and `
        ($identityStaging -match 'github_owner_id\s*=\s*"replace-with-numeric-owner-id"') -and `
        ($identityStaging -match 'github_repository_id\s*=\s*"replace-with-numeric-repository-id"'))
Add-Check -Name "OIDC state policy is environment-scoped" `
    -Passed (($identityMain -match 'startswith\(prefix, "\$\{var\.project_name\}/\$\{var\.github_environment\}/"\)') -and `
        ($identityStaging -match 'terraform_state_prefixes\s*=\s*\["livento/staging/"\]'))
Add-Check -Name "Deployment policies require a permissions boundary" `
    -Passed (($identityMain -match 'precondition\s*\{') -and `
        ($identityMain -match 'length\(var\.deployment_policy_arns\) == 0 \|\| var\.permissions_boundary_arn != null'))

if ($StaticOnly) {
    Add-Check -Name "Examples retain explicit replacement markers" `
        -Passed ((Test-PlaceholderValue $stateBucket) -and (Test-PlaceholderValue $stateKmsKeyArn) -and `
            (Test-PlaceholderValue $certificateArn) -and (Test-PlaceholderValue $livekitUrl) -and `
            (Test-PlaceholderValue $aiRuntimeUrl))
}
else {
    Add-Check -Name "Runtime preflight never accepts example files" `
        -Passed ((-not $BackendConfig.EndsWith(".example")) -and (-not $VariableFile.EndsWith(".example")))
    $runtimeValues = @($stateBucket, $stateKmsKeyArn, $certificateArn, $livekitUrl, $aiRuntimeUrl)
    Add-Check -Name "Runtime configuration contains no placeholders" `
        -Passed (-not [bool]($runtimeValues | Where-Object { [string]::IsNullOrWhiteSpace($_) -or (Test-PlaceholderValue $_) }))
    Add-Check -Name "LiveKit endpoint uses secure WebSocket" -Passed ($livekitUrl -match '^wss://')
    Add-Check -Name "AI Runtime endpoint uses HTTPS" -Passed ($aiRuntimeUrl -match '^https://')

    if (-not $SkipDns) {
        Test-DnsHost -HostName $ApiHost
        Test-DnsHost -HostName $WebHost
    }

    if (-not (Get-Command aws -ErrorAction SilentlyContinue)) {
        Add-Check -Name "AWS CLI is installed" -Passed $false
    }
    else {
        Add-Check -Name "AWS CLI is installed" -Passed $true
        try {
            $identity = Invoke-AwsReadOnly -Arguments @("sts", "get-caller-identity", "--output", "json") | ConvertFrom-Json
            $callerArn = [string]$identity.Arn
            $callerAccount = [string]$identity.Account
            Add-Check -Name "AWS caller is not root" -Passed ($callerArn -notmatch ':root$') -Detail $callerArn
            Add-Check -Name "AWS caller uses temporary assumed-role credentials" `
                -Passed ($callerArn -match '^arn:[^:]+:sts::[0-9]{12}:assumed-role/') -Detail $callerArn

            $configuredAccount = $ExpectedAccountId
            if ([string]::IsNullOrWhiteSpace($configuredAccount) -and $certificateArn -match '^arn:[^:]+:acm:[^:]+:([0-9]{12}):certificate/') {
                $configuredAccount = $Matches[1]
            }
            Add-Check -Name "AWS account matches staging configuration" `
                -Passed ((-not [string]::IsNullOrWhiteSpace($configuredAccount)) -and $callerAccount -eq $configuredAccount) `
                -Detail "caller=$callerAccount expected=$configuredAccount"
            $expectedBoundaryPattern = '^arn:[^:]+:iam::{0}:policy/[A-Za-z0-9+=,.@_/-]+$' -f [regex]::Escape($configuredAccount)
            Add-Check -Name "Approved permissions boundary ARN is explicit" `
                -Passed ((-not [string]::IsNullOrWhiteSpace($ExpectedPermissionsBoundaryArn)) -and `
                    ($ExpectedPermissionsBoundaryArn -match $expectedBoundaryPattern)) `
                -Detail $ExpectedPermissionsBoundaryArn

            $roleName = ""
            if ($callerArn -match ':assumed-role/([^/]+)/') { $roleName = $Matches[1] }
            Add-Check -Name "AWS caller uses the exact staging deployment role" `
                -Passed ($roleName -eq $ExpectedDeploymentRoleName) `
                -Detail "caller=$roleName expected=$ExpectedDeploymentRoleName"
            if (-not [string]::IsNullOrWhiteSpace($roleName)) {
                try {
                    $role = Invoke-AwsReadOnly -Arguments @("iam", "get-role", "--role-name", $roleName, "--output", "json") | ConvertFrom-Json
                    $boundaryArn = ""
                    if ($null -ne $role.Role.PermissionsBoundary) {
                        $boundaryArn = [string]$role.Role.PermissionsBoundary.PermissionsBoundaryArn
                    }
                    Add-Check -Name "Deployment role has a permissions boundary" `
                        -Passed (-not [string]::IsNullOrWhiteSpace($boundaryArn))
                    Add-Check -Name "Deployment role uses the approved permissions boundary" `
                        -Passed ((-not [string]::IsNullOrWhiteSpace($ExpectedPermissionsBoundaryArn)) -and `
                            ($boundaryArn -eq $ExpectedPermissionsBoundaryArn)) `
                        -Detail "actual=$boundaryArn expected=$ExpectedPermissionsBoundaryArn"
                    Add-Check -Name "Deployment role session is at most one hour" -Passed ([int]$role.Role.MaxSessionDuration -le 3600)
                }
                catch {
                    Add-Check -Name "Deployment role guardrails are readable" -Passed $false -Detail "iam:GetRole is required for preflight."
                }
            }

            try {
                $certificate = Invoke-AwsReadOnly -Arguments @("acm", "describe-certificate", "--certificate-arn", $certificateArn, "--region", $applicationRegion, "--output", "json") | ConvertFrom-Json
                $certificateNames = @([string]$certificate.Certificate.DomainName) + @($certificate.Certificate.SubjectAlternativeNames | ForEach-Object { [string]$_ })
                Add-Check -Name "ACM certificate is issued" -Passed ([string]$certificate.Certificate.Status -eq "ISSUED")
                Add-Check -Name "ACM certificate covers staging API" -Passed (Test-CertificateHost -Names $certificateNames -HostName $ApiHost)
                Add-Check -Name "ACM certificate covers staging web" -Passed (Test-CertificateHost -Names $certificateNames -HostName $WebHost)
            }
            catch {
                Add-Check -Name "ACM staging certificate is readable" -Passed $false -Detail "Certificate is missing, unissued or inaccessible."
            }

            try {
                $null = Invoke-AwsReadOnly -Arguments @("s3api", "head-bucket", "--bucket", $stateBucket)
                Add-Check -Name "Terraform state bucket is accessible" -Passed $true
                $versioning = Invoke-AwsReadOnly -Arguments @("s3api", "get-bucket-versioning", "--bucket", $stateBucket, "--output", "json") | ConvertFrom-Json
                Add-Check -Name "Terraform state bucket versioning is enabled" -Passed ([string]$versioning.Status -eq "Enabled")
                $publicAccess = Invoke-AwsReadOnly -Arguments @("s3api", "get-public-access-block", "--bucket", $stateBucket, "--output", "json") | ConvertFrom-Json
                $block = $publicAccess.PublicAccessBlockConfiguration
                Add-Check -Name "Terraform state bucket blocks every public access path" `
                    -Passed ($block.BlockPublicAcls -and $block.IgnorePublicAcls -and $block.BlockPublicPolicy -and $block.RestrictPublicBuckets)
                $encryption = Invoke-AwsReadOnly -Arguments @("s3api", "get-bucket-encryption", "--bucket", $stateBucket, "--output", "json") | ConvertFrom-Json
                $encryptionRule = @($encryption.ServerSideEncryptionConfiguration.Rules)[0].ApplyServerSideEncryptionByDefault
                Add-Check -Name "Terraform state bucket uses the reviewed KMS key" `
                    -Passed (($encryptionRule.SSEAlgorithm -eq "aws:kms") -and `
                        ([string]$encryptionRule.KMSMasterKeyID -in @($stateKmsKeyArn, ($stateKmsKeyArn -replace '^arn:[^:]+:kms:[^:]+:[0-9]{12}:key/', ''))))
            }
            catch {
                Add-Check -Name "Terraform state controls are readable" -Passed $false -Detail "S3 read-only state checks failed."
            }

            try {
                $key = Invoke-AwsReadOnly -Arguments @("kms", "describe-key", "--key-id", $stateKmsKeyArn, "--region", $stateRegion, "--output", "json") | ConvertFrom-Json
                Add-Check -Name "Terraform state KMS key is enabled" `
                    -Passed (($key.KeyMetadata.Enabled -eq $true) -and ([string]$key.KeyMetadata.KeyState -eq "Enabled"))
            }
            catch {
                Add-Check -Name "Terraform state KMS key is readable" -Passed $false -Detail "KMS read-only check failed."
            }
        }
        catch {
            Add-Check -Name "AWS caller identity is available" -Passed $false -Detail $_.Exception.Message
        }
    }
}

$failedChecks = @($checks | Where-Object { -not $_.Passed })
$result = [pscustomobject]@{
    mode        = ($StaticOnly ? "static" : "runtime")
    ready       = $failedChecks.Count -eq 0
    generatedAt = [DateTimeOffset]::UtcNow.ToString("o")
    checks      = $checks
}

if ($OutputFormat -eq "Json") {
    $result | ConvertTo-Json -Depth 6
}
else {
    foreach ($check in $checks) {
        $status = $check.Passed ? "PASS" : "FAIL"
        $detail = [string]$check.Detail
        Write-Host "[$status] $($check.Name)$([string]::IsNullOrWhiteSpace($detail) ? '' : " - $detail")"
    }
    Write-Host ""
    if ($result.ready) {
        Write-Host "Livento staging prerequisite gate passed in $($result.mode) mode."
    }
    else {
        Write-Host "Livento staging prerequisite gate failed with $($failedChecks.Count) unmet prerequisite(s)."
    }
}

if (-not $result.ready) { exit 1 }
