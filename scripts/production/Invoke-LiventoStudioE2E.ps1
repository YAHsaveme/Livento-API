[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$TenantID,
    [Parameter(Mandatory)][string]$CastFile,
    [string]$ApiBaseURL = "https://api.livento.me/api/v1",
    [string[]]$DestinationID = @(),
    [switch]$Execute,
    [switch]$ProductionProvider,
    [switch]$KeepResources,
    [switch]$AllowInsecureLocal,
    [timespan]$MediaTimeout = [timespan]::FromSeconds(45),
    [timespan]$EgressTimeout = [timespan]::FromSeconds(90),
    [timespan]$RecordingTimeout = [timespan]::FromMinutes(2),
    [timespan]$SpeechTimeout = [timespan]::FromSeconds(45),
    [timespan]$HoldDuration = [timespan]::FromSeconds(10)
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw "Go was not found. Install the repository-supported Go toolchain before running the E2E gate."
}
if ([string]::IsNullOrWhiteSpace($TenantID)) {
    throw "TenantID is required."
}

$resolvedCastFile = (Resolve-Path -LiteralPath $CastFile -ErrorAction Stop).Path
$castJson = Get-Content -Raw -Encoding UTF8 -LiteralPath $resolvedCastFile
if ([string]::IsNullOrWhiteSpace($castJson)) {
    throw "CastFile must contain a JSON array with 2 to 4 KOL bindings."
}

$repositoryRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$toolDirectory = Join-Path $repositoryRoot "cmd\stream-service"
$variableNames = @(
    "LIVENTO_E2E_API_BASE_URL",
    "LIVENTO_E2E_ACCESS_TOKEN",
    "LIVENTO_E2E_TENANT_ID",
    "LIVENTO_E2E_CAST_JSON",
    "LIVENTO_E2E_DESTINATION_IDS",
    "LIVENTO_E2E_CONFIRM"
)
$previousValues = @{}
foreach ($name in $variableNames) {
    $previousValues[$name] = [Environment]::GetEnvironmentVariable($name, "Process")
}

$secureToken = $null
$tokenPointer = [IntPtr]::Zero
$plainToken = $null
try {
    $plainToken = [Environment]::GetEnvironmentVariable("LIVENTO_E2E_ACCESS_TOKEN", "Process")
    if ($Execute -and [string]::IsNullOrWhiteSpace($plainToken)) {
        $secureToken = Read-Host "Enter an owner/admin access token for the dedicated E2E workspace" -AsSecureString
        $tokenPointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secureToken)
        $plainToken = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($tokenPointer)
    }
    if ($Execute -and [string]::IsNullOrWhiteSpace($plainToken)) {
        throw "The access token cannot be empty."
    }

    [Environment]::SetEnvironmentVariable("LIVENTO_E2E_API_BASE_URL", $ApiBaseURL.TrimEnd("/"), "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_E2E_ACCESS_TOKEN", $plainToken, "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_E2E_TENANT_ID", $TenantID.Trim(), "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_E2E_CAST_JSON", $castJson, "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_E2E_DESTINATION_IDS", ($DestinationID | ForEach-Object { $_.Trim() } | Where-Object { $_ }) -join ",", "Process")
    if ($Execute) {
        [Environment]::SetEnvironmentVariable("LIVENTO_E2E_CONFIRM", "RUN_PROVIDER_E2E", "Process")
    }

    $sandboxValue = (-not [bool]$ProductionProvider).ToString().ToLowerInvariant()
    $arguments = @(
        "run", "./tools/studio-production-e2e",
        "-sandbox=$sandboxValue",
        "-media-timeout=$($MediaTimeout.TotalSeconds)s",
        "-egress-timeout=$($EgressTimeout.TotalSeconds)s",
        "-recording-timeout=$($RecordingTimeout.TotalSeconds)s",
        "-speech-timeout=$($SpeechTimeout.TotalSeconds)s",
        "-hold-duration=$($HoldDuration.TotalSeconds)s"
    )
    if ($Execute) {
        $arguments += "-execute"
    }
    if ($KeepResources) {
        $arguments += "-keep-resources"
    }
    if ($AllowInsecureLocal) {
        $arguments += "-allow-insecure-local"
    }

    Push-Location -LiteralPath $toolDirectory
    try {
        & go @arguments
        if ($LASTEXITCODE -ne 0) {
            throw "Studio production E2E returned exit code $LASTEXITCODE."
        }
    }
    finally {
        Pop-Location
    }
}
finally {
    foreach ($name in $variableNames) {
        [Environment]::SetEnvironmentVariable($name, $previousValues[$name], "Process")
    }
    if ($tokenPointer -ne [IntPtr]::Zero) {
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($tokenPointer)
    }
    $plainToken = $null
    $secureToken = $null
    $castJson = $null
}
