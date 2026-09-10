[CmdletBinding()]
param(
    [string]$EnvFile = (Join-Path $PSScriptRoot "..\..\deployments\free-preview\runtime.env"),
    [string]$FrontendOrigin = "https://livento.vercel.app",
    [string]$ApiOrigin = "https://api.livento.me",
    [switch]$RequirePartnerPlatforms
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Read-DotEnv {
    param([Parameter(Mandatory)][string]$Path)

    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        throw "Environment file was not found: $Path. Run deployments/free-preview/configure-secrets.sh on the server first."
    }

    $values = @{}
    foreach ($line in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith("#")) {
            continue
        }
        $separator = $trimmed.IndexOf("=")
        if ($separator -lt 1) {
            continue
        }
        $name = $trimmed.Substring(0, $separator).Trim()
        $value = $trimmed.Substring($separator + 1).Trim()
        $values[$name] = $value
    }
    return $values
}

function Test-ConfiguredValue {
    param(
        [Parameter(Mandatory)][hashtable]$Values,
        [Parameter(Mandatory)][string]$Name
    )

    if (-not $Values.ContainsKey($Name)) {
        return $false
    }
    $value = [string]$Values[$Name]
    return -not [string]::IsNullOrWhiteSpace($value) -and
        $value -notmatch "(?i)^(replace|change-me|todo|example|your-)" -and
        $value -notmatch "(?i)unconfigured\.invalid"
}

function Get-MissingVariables {
    param(
        [Parameter(Mandatory)][hashtable]$Values,
        [Parameter(Mandatory)][string[]]$Names
    )

    return @($Names | Where-Object { -not (Test-ConfiguredValue -Values $Values -Name $_) })
}

function Write-ConfigurationStatus {
    param(
        [Parameter(Mandatory)][string]$Name,
        [Parameter(Mandatory)][string[]]$RequiredVariables,
        [Parameter(Mandatory)][hashtable]$Values,
        [Parameter(Mandatory)][string]$Portal,
        [Parameter(Mandatory)][bool]$Blocking,
        [Parameter(Mandatory)][Collections.Generic.List[string]]$Failures
    )

    $missing = @(Get-MissingVariables -Values $Values -Names $RequiredVariables)
    if ($missing.Count -eq 0) {
        Write-Host "[READY] $Name"
        return
    }

    $level = if ($Blocking) { "MISSING" } else { "OPTIONAL" }
    Write-Host "[$level] $Name"
    Write-Host "  Variables: $($missing -join ', ')"
    Write-Host "  Portal: $Portal"
    if ($Blocking) {
        $Failures.Add($Name)
    }
}

$resolvedEnvFile = (Resolve-Path -LiteralPath $EnvFile -ErrorAction Stop).Path
$values = Read-DotEnv -Path $resolvedEnvFile
$failures = [Collections.Generic.List[string]]::new()

Write-Host "Livento platform configuration audit"
Write-Host "Environment file: $resolvedEnvFile"
Write-Host "Secret values are never displayed."
Write-Host ""

$internalRequirements = @(
    "PLATFORM_TOKEN_ENCRYPTION_KEY",
    "PLATFORM_CONNECTOR_INTERNAL_SECRET",
    "PLATFORM_OAUTH_STATE_SECRET",
    "PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS",
    "TIKTOK_OAUTH_STATE_SECRET",
    "FACEBOOK_WEBHOOK_VERIFY_TOKEN",
    "INSTAGRAM_WEBHOOK_VERIFY_TOKEN",
    "YOUTUBE_WEBHOOK_VERIFY_TOKEN",
    "YOUTUBE_WEBHOOK_SECRET",
    "TWITCH_EVENTSUB_SECRET",
    "SHOPEE_PUSH_SECRET",
    "LAZADA_WEBHOOK_SECRET",
    "ZALO_OA_WEBHOOK_SECRET",
    "X_WEBHOOK_SECRET",
    "LINKEDIN_WEBHOOK_SECRET",
    "KICK_WEBHOOK_SECRET",
    "CUSTOM_PLATFORM_WEBHOOK_SECRET"
)
$missingInternal = @(Get-MissingVariables -Values $values -Names $internalRequirements)
if ($missingInternal.Count -eq 0) {
    Write-Host "[READY] Livento-managed encryption, OAuth and webhook secrets"
}
else {
    Write-Host "[MISSING] Livento-managed encryption, OAuth and webhook secrets"
    Write-Host "  Variables: $($missingInternal -join ', ')"
    Write-Host "  Fix: run deployments/free-preview/configure-secrets.sh on the server."
    $failures.Add("Livento-managed secrets")
}

$corePlatforms = @(
    @{
        Name = "TikTok"
        Required = @("TIKTOK_CLIENT_KEY", "TIKTOK_CLIENT_SECRET")
        Portal = "https://developers.tiktok.com/app/7649959505186834448/pending"
    },
    @{
        Name = "TikTok Shop"
        Required = @("TIKTOK_SHOP_APP_KEY", "TIKTOK_SHOP_APP_SECRET", "TIKTOK_SHOP_SERVICE_ID")
        Portal = "https://partner.tiktokshop.com/"
    },
    @{
        Name = "YouTube"
        Required = @("GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET")
        Portal = "https://console.cloud.google.com/apis/credentials"
    },
    @{
        Name = "Facebook"
        Required = @("FACEBOOK_APP_ID", "FACEBOOK_APP_SECRET", "FACEBOOK_GRAPH_API_VERSION")
        Portal = "https://developers.facebook.com/apps/"
    },
    @{
        Name = "Twitch"
        Required = @("TWITCH_CLIENT_ID", "TWITCH_CLIENT_SECRET")
        Portal = "https://dev.twitch.tv/console/apps"
    }
)

foreach ($platform in $corePlatforms) {
    Write-ConfigurationStatus `
        -Name $platform.Name `
        -RequiredVariables $platform.Required `
        -Values $values `
        -Portal $platform.Portal `
        -Blocking $true `
        -Failures $failures
}

$partnerPlatforms = @(
    @{ Name = "Shopee"; Required = @("SHOPEE_PARTNER_ID", "SHOPEE_PARTNER_KEY"); Portal = "https://open.shopee.com/" },
    @{ Name = "Lazada"; Required = @("LAZADA_APP_KEY", "LAZADA_APP_SECRET"); Portal = "https://open.lazada.com/" },
    @{ Name = "Zalo OA"; Required = @("ZALO_APP_ID", "ZALO_APP_SECRET"); Portal = "https://developers.zalo.me/" },
    @{ Name = "X"; Required = @("X_CLIENT_ID", "X_CLIENT_SECRET"); Portal = "https://developer.x.com/en/portal/dashboard" },
    @{ Name = "LinkedIn"; Required = @("LINKEDIN_CLIENT_ID", "LINKEDIN_CLIENT_SECRET"); Portal = "https://www.linkedin.com/developers/apps" },
    @{ Name = "Kick"; Required = @("KICK_CLIENT_ID", "KICK_CLIENT_SECRET"); Portal = "https://dev.kick.com/" }
)

foreach ($platform in $partnerPlatforms) {
    Write-ConfigurationStatus `
        -Name $platform.Name `
        -RequiredVariables $platform.Required `
        -Values $values `
        -Portal $platform.Portal `
        -Blocking ([bool]$RequirePartnerPlatforms) `
        -Failures $failures
}

Write-Host ""
Write-Host "OAuth callbacks to enter in provider portals:"
Write-Host "  TikTok: $($FrontendOrigin.TrimEnd('/'))/tiktok/oauth/callback"
Write-Host "  YouTube, Facebook, Twitch, TikTok Shop: $($FrontendOrigin.TrimEnd('/'))/platforms/oauth/callback"
Write-Host "Webhook callbacks to enter after the HTTPS API is reachable:"
Write-Host "  TikTok: $($ApiOrigin.TrimEnd('/'))/api/v1/webhook/tiktok"
Write-Host "  Facebook: $($ApiOrigin.TrimEnd('/'))/api/v1/webhook/facebook"
Write-Host "  YouTube: $($ApiOrigin.TrimEnd('/'))/api/v1/webhook/youtube"
Write-Host "  Twitch: $($ApiOrigin.TrimEnd('/'))/api/v1/webhook/twitch"

if ($failures.Count -gt 0) {
    Write-Host ""
    Write-Host "Configuration is incomplete for $($failures.Count) required area(s)."
    exit 1
}

Write-Host ""
Write-Host "All required platform credentials are configured. Provider approval and an end-to-end sandbox test are still required before enabling live flags."
