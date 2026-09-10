[CmdletBinding(SupportsShouldProcess)]
param(
    [string]$Region = "ap-northeast-2",
    [string]$ParameterName = "/livento/prod/shared/OTEL_COLLECTOR_CONFIG",
    [switch]$Apply,
    [switch]$Overwrite
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Assert-Command {
    param([Parameter(Mandatory)][string]$Name)

    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "Required command '$Name' was not found."
    }
}

function Get-AwsIdentity {
    $raw = & aws sts get-caller-identity --output json 2>&1
    if ($LASTEXITCODE -ne 0) {
        throw "Unable to read the AWS caller identity. Authenticate with an approved production role first."
    }

    $identity = $raw | ConvertFrom-Json
    if ([string]$identity.Arn -match ":root$") {
        throw "Refusing to publish production configuration with the AWS account root identity."
    }
    return $identity
}

Assert-Command -Name "aws"
$identity = Get-AwsIdentity
$repositoryRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$configPath = Resolve-Path (Join-Path $repositoryRoot "deployments\observability\aws\ecs-collector.xray.yaml")
$configBytes = [IO.File]::ReadAllBytes($configPath)

if ($configBytes.Length -gt 4096) {
    throw "Collector configuration exceeds the 4 KiB SSM Standard parameter limit."
}

Write-Host "AWS identity: $($identity.Arn)"
Write-Host "Region: $Region"
Write-Host "Parameter: $ParameterName"
Write-Host "Config SHA-256: $([Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($configBytes)).ToLowerInvariant())"

if (-not $Apply) {
    Write-Host "Dry run only. Re-run with -Apply after review."
    exit 0
}

if ($PSCmdlet.ShouldProcess($ParameterName, "Publish versioned ADOT Collector configuration")) {
    $arguments = @(
        "ssm", "put-parameter",
        "--region", $Region,
        "--name", $ParameterName,
        "--description", "Livento production ADOT Collector configuration for ECS X-Ray export.",
        "--value", "file://$configPath",
        "--type", "String",
        "--tier", "Standard"
    )
    if ($Overwrite) {
        $arguments += "--overwrite"
    }

    & aws @arguments
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to publish '$ParameterName'."
    }
}
