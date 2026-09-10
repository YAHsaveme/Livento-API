[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$TenantID,
    [Parameter(Mandatory)][string]$SessionID,
    [string]$ApiBaseURL = "https://api-staging.livento.me/api/v1",
    [ValidateSet("Local", "Staging", "Production")][string]$TargetEnvironment = "Staging",
    [ValidateSet("Canary", "Baseline")][string]$Profile = "Canary",
    [ValidateSet(
        "desktop_companion",
        "obs_companion",
        "tiktok_studio_companion",
        "youtube_live_control_room",
        "facebook_live_producer"
    )][string]$Source = "tiktok_studio_companion",
    [switch]$Execute,
    [switch]$AllowInsecureLocal,
    [switch]$AllowProduction
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw "Go was not found. Install the repository-supported Go toolchain before running the comment relay canary."
}
if ([string]::IsNullOrWhiteSpace($TenantID)) {
    throw "TenantID is required."
}
$parsedSessionID = [Guid]::Empty
if (-not [Guid]::TryParse($SessionID, [ref]$parsedSessionID)) {
    throw "SessionID must be a valid UUID."
}
if ($TargetEnvironment -eq "Production" -and -not $AllowProduction) {
    throw "Production requires -AllowProduction and the probe's second confirmation gate."
}
if ($TargetEnvironment -eq "Production" -and $Profile -ne "Canary") {
    throw "The Baseline profile is intentionally disabled for production. Run it only in staging."
}

$profileConfig = if ($Profile -eq "Baseline") {
    @{
        Messages = 300
        Concurrency = 4
        TargetRPS = 10
        P95Threshold = "750ms"
        MaxErrorRate = "0.01"
    }
}
else {
    @{
        Messages = 3
        Concurrency = 1
        TargetRPS = 2
        P95Threshold = "1500ms"
        MaxErrorRate = "0"
    }
}

$repositoryRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$toolDirectory = Join-Path $repositoryRoot "cmd\platform-connector-service"
$variableNames = @(
    "LIVENTO_COMMENT_RELAY_API_BASE_URL",
    "LIVENTO_COMMENT_RELAY_ACCESS_TOKEN",
    "LIVENTO_COMMENT_RELAY_TENANT_ID",
    "LIVENTO_COMMENT_RELAY_SESSION_ID",
    "LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT",
    "LIVENTO_COMMENT_RELAY_CONFIRM",
    "LIVENTO_COMMENT_RELAY_PRODUCTION_CONFIRM"
)
$previousValues = @{}
foreach ($name in $variableNames) {
    $previousValues[$name] = [Environment]::GetEnvironmentVariable($name, "Process")
}

$secureToken = $null
$tokenPointer = [IntPtr]::Zero
$plainToken = $null
try {
    $plainToken = [Environment]::GetEnvironmentVariable("LIVENTO_COMMENT_RELAY_ACCESS_TOKEN", "Process")
    if ($Execute -and [string]::IsNullOrWhiteSpace($plainToken)) {
        $secureToken = Read-Host "Enter an owner/admin token for the dedicated release-test workspace" -AsSecureString
        $tokenPointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secureToken)
        $plainToken = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($tokenPointer)
    }
    if ($Execute -and [string]::IsNullOrWhiteSpace($plainToken)) {
        throw "The access token cannot be empty."
    }

    [Environment]::SetEnvironmentVariable("LIVENTO_COMMENT_RELAY_API_BASE_URL", $ApiBaseURL.TrimEnd("/"), "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_COMMENT_RELAY_ACCESS_TOKEN", $plainToken, "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_COMMENT_RELAY_TENANT_ID", $TenantID.Trim(), "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_COMMENT_RELAY_SESSION_ID", $parsedSessionID.ToString(), "Process")
    [Environment]::SetEnvironmentVariable("LIVENTO_COMMENT_RELAY_TARGET_ENVIRONMENT", $TargetEnvironment.ToLowerInvariant(), "Process")
    if ($Execute) {
        [Environment]::SetEnvironmentVariable("LIVENTO_COMMENT_RELAY_CONFIRM", "RUN_COMMENT_RELAY_CANARY", "Process")
    }
    if ($Execute -and $TargetEnvironment -eq "Production" -and $AllowProduction) {
        [Environment]::SetEnvironmentVariable(
            "LIVENTO_COMMENT_RELAY_PRODUCTION_CONFIRM",
            "I_ACCEPT_COMMENT_RELAY_PRODUCTION_CANARY",
            "Process"
        )
    }

    $arguments = @(
        "run", "./tools/comment-relay-canary",
        "-messages=$($profileConfig.Messages)",
        "-concurrency=$($profileConfig.Concurrency)",
        "-target-rps=$($profileConfig.TargetRPS)",
        "-p95-threshold=$($profileConfig.P95Threshold)",
        "-max-error-rate=$($profileConfig.MaxErrorRate)",
        "-source=$Source"
    )
    if ($Execute) {
        $arguments += "-execute"
    }
    if ($AllowInsecureLocal) {
        $arguments += "-allow-insecure-local"
    }
    if ($AllowProduction) {
        $arguments += "-allow-production"
    }

    Push-Location -LiteralPath $toolDirectory
    try {
        & go @arguments
        if ($LASTEXITCODE -ne 0) {
            throw "Comment relay canary returned exit code $LASTEXITCODE."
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
}
