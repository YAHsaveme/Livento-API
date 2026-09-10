[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$OutputDirectory,
    [Parameter(Mandatory)][ValidatePattern('^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$')][string]$StateBucketName,
    [Parameter(Mandatory)][ValidatePattern('^arn:[^:]+:kms:ap-southeast-1:[0-9]{12}:key/.+$')][string]$StateKmsKeyArn,
    [Parameter(Mandatory)][ValidatePattern('^arn:[^:]+:acm:ap-northeast-2:[0-9]{12}:certificate/.+$')][string]$CertificateArn,
    [Parameter(Mandatory)][ValidatePattern('^wss://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/?$')][string]$LivekitUrl,
    [Parameter(Mandatory)][ValidatePattern('^https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/?$')][string]$AiRuntimeBaseUrl,
    [Parameter(Mandatory)][ValidatePattern('^[a-z][a-z0-9-]{10,254}$')][string]$DatabaseFinalSnapshotIdentifier,
    [switch]$Force
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$repositoryRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$templateRoot = Join-Path $repositoryRoot "infrastructure\environments\production"
$backendTemplatePath = Join-Path $templateRoot "staging.backend.hcl.example"
$variablesTemplatePath = Join-Path $templateRoot "staging.tfvars.example"
$resolvedOutputDirectory = [IO.Path]::GetFullPath($OutputDirectory)
$backendOutputPath = Join-Path $resolvedOutputDirectory "staging.backend.hcl"
$variablesOutputPath = Join-Path $resolvedOutputDirectory "staging.tfvars"

foreach ($value in @(
        $StateBucketName,
        $StateKmsKeyArn,
        $CertificateArn,
        $LivekitUrl,
        $AiRuntimeBaseUrl,
        $DatabaseFinalSnapshotIdentifier
    )) {
    if ($value -match '(?i)(replace|placeholder|example|000000000000|123456789012)') {
        throw "Staging plan configuration contains a placeholder value."
    }
}

if (($StateKmsKeyArn -split ':')[4] -ne ($CertificateArn -split ':')[4]) {
    throw "Terraform state KMS and staging certificate must belong to the same approved AWS account."
}

foreach ($outputPath in @($backendOutputPath, $variablesOutputPath)) {
    if ((Test-Path -LiteralPath $outputPath) -and -not $Force) {
        throw "Refusing to overwrite existing staging plan configuration: $outputPath"
    }
}

$backend = Get-Content -Raw -Encoding UTF8 $backendTemplatePath
$backend = $backend.Replace("livento-replace-account-id-terraform-state", $StateBucketName)
$backend = $backend.Replace("arn:aws:kms:ap-southeast-1:000000000000:key/replace", $StateKmsKeyArn)

$variables = Get-Content -Raw -Encoding UTF8 $variablesTemplatePath
$variables = $variables.Replace(
    "arn:aws:acm:ap-northeast-2:123456789012:certificate/replace-with-staging-certificate",
    $CertificateArn
)
$variables = $variables.Replace("wss://replace-with-staging.livekit.cloud", $LivekitUrl)
$variables = $variables.Replace("https://replace-with-staging-ai-runtime.example", $AiRuntimeBaseUrl)
$variables = $variables.Replace("livento-staging-postgres-final-replace-date", $DatabaseFinalSnapshotIdentifier)

if (($backend + $variables) -match '(?i)(replace|placeholder|example|000000000000|123456789012)') {
    throw "Generated staging plan configuration still contains a placeholder."
}
if ($backend -match '(?im)^\s*(access_key|secret_key|token|profile)\s*=') {
    throw "Generated backend configuration must not embed AWS credentials or a profile."
}

[IO.Directory]::CreateDirectory($resolvedOutputDirectory) | Out-Null
$utf8NoBom = [Text.UTF8Encoding]::new($false)
[IO.File]::WriteAllText($backendOutputPath, $backend, $utf8NoBom)
[IO.File]::WriteAllText($variablesOutputPath, $variables, $utf8NoBom)

[pscustomobject]@{
    backendConfig = $backendOutputPath
    variableFile  = $variablesOutputPath
    containsSecretMaterial = $false
} | ConvertTo-Json
