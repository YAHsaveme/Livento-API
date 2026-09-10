[CmdletBinding(SupportsShouldProcess)]
param(
    [Parameter(Mandatory)]
    [ValidateSet(
        "DATABASE_URL",
        "TIKTOK_CLIENT_KEY",
        "TIKTOK_CLIENT_SECRET",
        "TIKTOK_SHOP_APP_KEY",
        "TIKTOK_SHOP_APP_SECRET",
        "TIKTOK_SHOP_SERVICE_ID",
        "GOOGLE_CLIENT_ID",
        "GOOGLE_CLIENT_SECRET",
        "FACEBOOK_APP_ID",
        "FACEBOOK_APP_SECRET",
        "FACEBOOK_GRAPH_API_VERSION",
        "TWITCH_CLIENT_ID",
        "TWITCH_CLIENT_SECRET",
        "SHOPEE_PARTNER_ID",
        "SHOPEE_PARTNER_KEY",
        "LAZADA_APP_KEY",
        "LAZADA_APP_SECRET",
        "ZALO_APP_ID",
        "ZALO_APP_SECRET",
        "X_CLIENT_ID",
        "X_CLIENT_SECRET",
        "LINKEDIN_CLIENT_ID",
        "LINKEDIN_CLIENT_SECRET",
        "KICK_CLIENT_ID",
        "KICK_CLIENT_SECRET",
        "AI_RUNTIME_VIEWER_TOKEN",
        "AI_RUNTIME_ADMIN_TOKEN",
        "AI_WEBHOOK_SECRET",
        "LIVEAVATAR_API_KEY",
        "LIVEAVATAR_LLM_API_KEY",
        "LIVEAVATAR_TTS_API_KEY",
        "LIVEKIT_API_KEY",
        "LIVEKIT_API_SECRET"
    )]
    [string]$Name,
    [string]$Region = "ap-northeast-2",
    [string]$Prefix = "/livento/prod",
    [string]$KmsKeyId = ""
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

if (-not (Get-Command aws -ErrorAction SilentlyContinue)) {
    throw "AWS CLI was not found."
}

$identityRaw = & aws sts get-caller-identity --output json 2>&1
if ($LASTEXITCODE -ne 0) {
    throw "Authenticate with an approved production role before storing external credentials."
}
$identity = $identityRaw | ConvertFrom-Json
if ([string]$identity.Arn -match ":root$") {
    throw "Refusing to manage production secrets with the AWS account root identity."
}
if ([string]::IsNullOrWhiteSpace($KmsKeyId)) {
    throw "-KmsKeyId is required so production external secrets use the reviewed customer-managed key."
}

$paths = @{
    DATABASE_URL            = "/shared/DATABASE_URL"
    TIKTOK_CLIENT_KEY       = "/platform-connector-service/TIKTOK_CLIENT_KEY"
    TIKTOK_CLIENT_SECRET    = "/platform-connector-service/TIKTOK_CLIENT_SECRET"
    TIKTOK_SHOP_APP_KEY     = "/platform-connector-service/TIKTOK_SHOP_APP_KEY"
    TIKTOK_SHOP_APP_SECRET  = "/platform-connector-service/TIKTOK_SHOP_APP_SECRET"
    TIKTOK_SHOP_SERVICE_ID  = "/platform-connector-service/TIKTOK_SHOP_SERVICE_ID"
    GOOGLE_CLIENT_ID        = "/platform-connector-service/GOOGLE_CLIENT_ID"
    GOOGLE_CLIENT_SECRET    = "/platform-connector-service/GOOGLE_CLIENT_SECRET"
    FACEBOOK_APP_ID         = "/platform-connector-service/FACEBOOK_APP_ID"
    FACEBOOK_APP_SECRET     = "/platform-connector-service/FACEBOOK_APP_SECRET"
    FACEBOOK_GRAPH_API_VERSION = "/platform-connector-service/FACEBOOK_GRAPH_API_VERSION"
    TWITCH_CLIENT_ID        = "/platform-connector-service/TWITCH_CLIENT_ID"
    TWITCH_CLIENT_SECRET    = "/platform-connector-service/TWITCH_CLIENT_SECRET"
    SHOPEE_PARTNER_ID       = "/platform-connector-service/SHOPEE_PARTNER_ID"
    SHOPEE_PARTNER_KEY      = "/platform-connector-service/SHOPEE_PARTNER_KEY"
    LAZADA_APP_KEY          = "/platform-connector-service/LAZADA_APP_KEY"
    LAZADA_APP_SECRET       = "/platform-connector-service/LAZADA_APP_SECRET"
    ZALO_APP_ID             = "/platform-connector-service/ZALO_APP_ID"
    ZALO_APP_SECRET         = "/platform-connector-service/ZALO_APP_SECRET"
    X_CLIENT_ID             = "/platform-connector-service/X_CLIENT_ID"
    X_CLIENT_SECRET         = "/platform-connector-service/X_CLIENT_SECRET"
    LINKEDIN_CLIENT_ID      = "/platform-connector-service/LINKEDIN_CLIENT_ID"
    LINKEDIN_CLIENT_SECRET  = "/platform-connector-service/LINKEDIN_CLIENT_SECRET"
    KICK_CLIENT_ID          = "/platform-connector-service/KICK_CLIENT_ID"
    KICK_CLIENT_SECRET      = "/platform-connector-service/KICK_CLIENT_SECRET"
    AI_RUNTIME_VIEWER_TOKEN = "/ai-connector-service/AI_RUNTIME_VIEWER_TOKEN"
    AI_RUNTIME_ADMIN_TOKEN  = "/ai-connector-service/AI_RUNTIME_ADMIN_TOKEN"
    AI_WEBHOOK_SECRET       = "/ai-connector-service/AI_WEBHOOK_SECRET"
    LIVEAVATAR_API_KEY      = "/ai-connector-service/LIVEAVATAR_API_KEY"
    LIVEAVATAR_LLM_API_KEY  = "/ai-connector-service/LIVEAVATAR_LLM_API_KEY"
    LIVEAVATAR_TTS_API_KEY  = "/ai-connector-service/LIVEAVATAR_TTS_API_KEY"
    LIVEKIT_API_KEY         = "/stream-service/LIVEKIT_API_KEY"
    LIVEKIT_API_SECRET      = "/stream-service/LIVEKIT_API_SECRET"
}

$secureValue = Read-Host "Enter $Name (input is hidden)" -AsSecureString
$pointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secureValue)
$plainValue = $null
$secretFile = $null
try {
    $plainValue = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($pointer)
    if ([string]::IsNullOrWhiteSpace($plainValue)) {
        throw "$Name cannot be empty."
    }

    $parameterName = ("/" + $Prefix.Trim("/")) + $paths[$Name]
    if ($PSCmdlet.ShouldProcess($parameterName, "Store external SecureString parameter")) {
        $secretFile = Join-Path ([IO.Path]::GetTempPath()) ("livento-secret-" + [Guid]::NewGuid().ToString("N"))
        [IO.File]::WriteAllText($secretFile, $plainValue, [Text.UTF8Encoding]::new($false))
        try {
            $arguments = @(
                "ssm", "put-parameter",
                "--region", $Region,
                "--name", $parameterName,
                "--description", "Externally issued $Name for Livento production.",
                "--value", "file://$secretFile",
                "--type", "SecureString",
                "--tier", "Standard",
                "--overwrite"
            )
            if ($KmsKeyId.Trim() -ne "") {
                $arguments += @("--key-id", $KmsKeyId.Trim())
            }
            $previousErrorActionPreference = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            $output = & aws @arguments 2>&1
            $exitCode = $LASTEXITCODE
            $ErrorActionPreference = $previousErrorActionPreference
            if ($exitCode -ne 0) {
                throw "Failed to store '$parameterName': $($output | Out-String)"
            }
        }
        finally {
            if (Test-Path -LiteralPath $secretFile -PathType Leaf) {
                $length = (Get-Item -LiteralPath $secretFile).Length
                $stream = [IO.File]::Open($secretFile, [IO.FileMode]::Open, [IO.FileAccess]::Write, [IO.FileShare]::None)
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
                Remove-Item -LiteralPath $secretFile -Force -ErrorAction SilentlyContinue
            }
        }
        Write-Host "Stored $parameterName without printing its value."
    }
}
finally {
    if ($pointer -ne [IntPtr]::Zero) {
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($pointer)
    }
    $plainValue = $null
    $secretFile = $null
}
