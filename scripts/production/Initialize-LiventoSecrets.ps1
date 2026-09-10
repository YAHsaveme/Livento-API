[CmdletBinding(SupportsShouldProcess)]
param(
    [string]$Region = "ap-northeast-2",
    [string]$Prefix = "/livento/prod",
    [string]$KmsKeyId = "",
    [switch]$Apply,
    [switch]$Overwrite
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Get-RandomBase64 {
    param([Parameter(Mandatory)][int]$ByteCount)

    $bytes = New-Object byte[] $ByteCount
    $generator = [Security.Cryptography.RandomNumberGenerator]::Create()
    try {
        $generator.GetBytes($bytes)
        return [Convert]::ToBase64String($bytes)
    }
    finally {
        [Array]::Clear($bytes, 0, $bytes.Length)
        $generator.Dispose()
    }
}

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
        throw "Refusing to manage production secrets with the AWS account root identity. Use an IAM Identity Center or least-privilege deployment role."
    }
    return $identity
}

function New-SecretValueFile {
    param([Parameter(Mandatory)][string]$Value)

    $path = Join-Path ([IO.Path]::GetTempPath()) ("livento-secret-" + [Guid]::NewGuid().ToString("N"))
    $encoding = [Text.UTF8Encoding]::new($false)
    [IO.File]::WriteAllText($path, $Value, $encoding)
    return $path
}

function Remove-SecretValueFile {
    param([Parameter(Mandatory)][string]$Path)

    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        return
    }

    try {
        $length = (Get-Item -LiteralPath $Path).Length
        $stream = [IO.File]::Open($Path, [IO.FileMode]::Open, [IO.FileAccess]::Write, [IO.FileShare]::None)
        try {
            $buffer = New-Object byte[] 4096
            $remaining = $length
            while ($remaining -gt 0) {
                $count = [Math]::Min($buffer.Length, $remaining)
                $stream.Write($buffer, 0, $count)
                $remaining -= $count
            }
            $stream.Flush()
        }
        finally {
            $stream.Dispose()
        }
    }
    finally {
        Remove-Item -LiteralPath $Path -Force -ErrorAction SilentlyContinue
    }
}

function Write-SecureStringParameter {
    param(
        [Parameter(Mandatory)][string]$Name,
        [Parameter(Mandatory)][string]$Value,
        [Parameter(Mandatory)][string]$Description
    )

    $secretFile = New-SecretValueFile -Value $Value
    try {
        $arguments = @(
            "ssm", "put-parameter",
            "--region", $Region,
            "--name", $Name,
            "--description", $Description,
            "--value", "file://$secretFile",
            "--type", "SecureString",
            "--tier", "Standard"
        )
        if ($Overwrite) {
            $arguments += "--overwrite"
        }
        if ($KmsKeyId.Trim() -ne "") {
            $arguments += @("--key-id", $KmsKeyId.Trim())
        }

        $previousErrorActionPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        $output = & aws @arguments 2>&1
        $exitCode = $LASTEXITCODE
        $ErrorActionPreference = $previousErrorActionPreference
        if ($exitCode -ne 0) {
            throw "Failed to store parameter '$Name': $($output | Out-String)"
        }
    }
    finally {
        Remove-SecretValueFile -Path $secretFile
    }
}

Assert-Command -Name "aws"
$identity = Get-AwsIdentity

$normalizedPrefix = "/" + $Prefix.Trim("/")
$streamWebhookSecret = Get-RandomBase64 -ByteCount 48
$budgetSecret = Get-RandomBase64 -ByteCount 48
$platformConnectorSecret = Get-RandomBase64 -ByteCount 48
$aiRuntimeMediaSecret = Get-RandomBase64 -ByteCount 48

$parameters = [ordered]@{
    "$normalizedPrefix/shared/JWT_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 64
        Description = "Shared JWT signing secret for Livento production services."
    }
    "$normalizedPrefix/shared/CSRF_KEY" = @{
        Value = Get-RandomBase64 -ByteCount 32
        Description = "CSRF signing key for Livento production HTTP services."
    }
    "$normalizedPrefix/shared/METRICS_BEARER_TOKEN" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Bearer token protecting Livento production metrics endpoints."
    }
    "$normalizedPrefix/audit-service/AUDIT_LOG_HMAC_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "HMAC key for the Livento production audit log chain."
    }
    "$normalizedPrefix/ai-connector-service/AI_RUNTIME_OPERATOR_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Internal authorization secret for Livento AI runtime operator routes."
    }
    "$normalizedPrefix/ai-connector-service/AI_RUNTIME_MEDIA_SECRET" = @{
        Value = $aiRuntimeMediaSecret
        Description = "Dedicated authorization secret for short-lived multi-KOL media capabilities."
    }
    "$normalizedPrefix/stream-service/AI_CONNECTOR_INTERNAL_SECRET" = @{
        Value = $aiRuntimeMediaSecret
        Description = "Shared authorization secret used only by stream-service to resolve multi-KOL media sources."
    }
    "$normalizedPrefix/stream-service/STUDIO_LAYOUT_SIGNING_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 64
        Description = "HMAC signing secret for short-lived managed Studio Egress layout manifests."
    }
    "$normalizedPrefix/ai-connector-service/STREAM_SERVICE_WEBHOOK_SECRET" = @{
        Value = $streamWebhookSecret
        Description = "Shared internal callback secret used by ai-connector-service."
    }
    "$normalizedPrefix/stream-service/STREAM_AI_WEBHOOK_SECRET" = @{
        Value = $streamWebhookSecret
        Description = "Shared internal callback secret used by stream-service."
    }
    "$normalizedPrefix/ai-connector-service/BUDGET_INTERNAL_SECRET" = @{
        Value = $budgetSecret
        Description = "Shared budget-policy authorization secret used by ai-connector-service."
    }
    "$normalizedPrefix/usage-service/BUDGET_INTERNAL_SECRET" = @{
        Value = $budgetSecret
        Description = "Shared budget-policy authorization secret used by usage-service."
    }
    "$normalizedPrefix/customer-service/CUSTOMER_INTERNAL_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Internal authorization secret for atomic subscription entitlement consumption."
    }
    "$normalizedPrefix/realtime-gateway/REALTIME_INTERNAL_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Internal authorization secret for realtime ingestion routes."
    }
    "$normalizedPrefix/platform-connector-service/PLATFORM_TOKEN_ENCRYPTION_KEY" = @{
        Value = Get-RandomBase64 -ByteCount 32
        Description = "AES-256-GCM key for encrypted platform tokens and broadcast destinations."
    }
    "$normalizedPrefix/platform-connector-service/PLATFORM_CONNECTOR_INTERNAL_SECRET" = @{
        Value = $platformConnectorSecret
        Description = "Shared authorization secret for resolving encrypted broadcast destinations."
    }
    "$normalizedPrefix/stream-service/PLATFORM_CONNECTOR_INTERNAL_SECRET" = @{
        Value = $platformConnectorSecret
        Description = "Shared authorization secret for stream-service destination resolution."
    }
    "$normalizedPrefix/platform-connector-service/TIKTOK_OAUTH_STATE_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "HMAC secret for TikTok OAuth state validation."
    }
    "$normalizedPrefix/platform-connector-service/TIKTOK_WEBHOOK_VERIFY_TOKEN" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Random challenge token for TikTok webhook endpoint verification."
    }
    "$normalizedPrefix/platform-connector-service/PLATFORM_OAUTH_STATE_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "HMAC secret for multi-platform OAuth state validation."
    }
    "$normalizedPrefix/platform-connector-service/FACEBOOK_WEBHOOK_VERIFY_TOKEN" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Random challenge token for Meta webhook endpoint verification."
    }
    "$normalizedPrefix/platform-connector-service/INSTAGRAM_WEBHOOK_VERIFY_TOKEN" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Random challenge token for Instagram webhook endpoint verification."
    }
    "$normalizedPrefix/platform-connector-service/YOUTUBE_WEBHOOK_VERIFY_TOKEN" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Random challenge token for YouTube webhook endpoint verification."
    }
    "$normalizedPrefix/platform-connector-service/YOUTUBE_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "HMAC secret used to verify YouTube push notifications."
    }
    "$normalizedPrefix/platform-connector-service/TWITCH_EVENTSUB_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "HMAC secret used to verify Twitch EventSub webhook messages."
    }
    "$normalizedPrefix/platform-connector-service/SHOPEE_PUSH_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Secret reserved for verified Shopee push notifications."
    }
    "$normalizedPrefix/platform-connector-service/LAZADA_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Secret reserved for verified Lazada webhook notifications."
    }
    "$normalizedPrefix/platform-connector-service/ZALO_OA_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Secret reserved for verified Zalo OA webhook notifications."
    }
    "$normalizedPrefix/platform-connector-service/X_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Secret reserved for verified X webhook notifications."
    }
    "$normalizedPrefix/platform-connector-service/LINKEDIN_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Secret reserved for verified LinkedIn webhook notifications."
    }
    "$normalizedPrefix/platform-connector-service/KICK_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "Secret reserved for verified Kick webhook notifications."
    }
    "$normalizedPrefix/platform-connector-service/CUSTOM_PLATFORM_WEBHOOK_SECRET" = @{
        Value = Get-RandomBase64 -ByteCount 48
        Description = "HMAC secret for Livento custom-platform webhook messages."
    }
}

Write-Host "AWS identity: $($identity.Arn)"
Write-Host "Region: $Region"
Write-Host "Parameters planned: $($parameters.Count)"
$parameters.Keys | ForEach-Object { Write-Host " - $_" }

if (-not $Apply) {
    Write-Host "Dry run only. Re-run with -Apply after assuming the approved production deployment role."
    exit 0
}
if ([string]::IsNullOrWhiteSpace($KmsKeyId)) {
    throw "-KmsKeyId is required with -Apply so production secrets use the reviewed customer-managed key."
}

foreach ($entry in $parameters.GetEnumerator()) {
    if ($PSCmdlet.ShouldProcess($entry.Key, "Store generated SecureString parameter")) {
        Write-SecureStringParameter `
            -Name $entry.Key `
            -Value $entry.Value.Value `
            -Description $entry.Value.Description
        Write-Host "Stored $($entry.Key)"
    }
}

Write-Host "Production-generated secrets were stored without printing their values."
