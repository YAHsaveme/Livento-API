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

function Assert-Command {
    param([Parameter(Mandatory)][string]$Name)

    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "Required command '$Name' was not found."
    }
}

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

function Get-RandomKafkaClusterId {
    $value = Get-RandomBase64 -ByteCount 16
    return $value.TrimEnd("=").Replace("+", "-").Replace("/", "_")
}

function Get-AwsIdentity {
    $raw = & aws sts get-caller-identity --output json 2>&1
    if ($LASTEXITCODE -ne 0) {
        throw "Unable to read AWS identity. Authenticate with an approved production role first."
    }
    $identity = $raw | ConvertFrom-Json
    if ([string]$identity.Arn -match ":root$") {
        throw "Refusing to manage production secrets with the AWS account root identity."
    }
    return $identity
}

function Remove-SensitiveFile {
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
        [Parameter(Mandatory)][string]$Description,
        [Parameter(Mandatory)][string]$TemporaryDirectory
    )

    $valuePath = Join-Path $TemporaryDirectory (([Guid]::NewGuid().ToString("N")) + ".value")
    [IO.File]::WriteAllText($valuePath, $Value, [Text.UTF8Encoding]::new($false))
    try {
        $arguments = @(
            "ssm", "put-parameter",
            "--region", $Region,
            "--name", $Name,
            "--description", $Description,
            "--type", "SecureString",
            "--tier", "Standard",
            "--value", "file://$valuePath"
        )
        if ($KmsKeyId.Trim() -ne "") {
            $arguments += @("--key-id", $KmsKeyId.Trim())
        }
        if ($Overwrite) {
            $arguments += "--overwrite"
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
        Remove-SensitiveFile -Path $valuePath
    }
}

Assert-Command -Name "aws"
$identity = Get-AwsIdentity
$normalizedPrefix = "/" + $Prefix.Trim("/")
$plannedNames = @(
    "$normalizedPrefix/data-node/TLS_CA_PEM",
    "$normalizedPrefix/data-node/TLS_CERT_PEM",
    "$normalizedPrefix/data-node/TLS_KEY_PEM",
    "$normalizedPrefix/data-node/REDIS_PASSWORD",
    "$normalizedPrefix/data-node/KAFKA_SASL_USERNAME",
    "$normalizedPrefix/data-node/KAFKA_SASL_PASSWORD",
    "$normalizedPrefix/data-node/KAFKA_CLUSTER_ID",
    "$normalizedPrefix/data-node/KAFKA_KEYSTORE_PASSWORD",
    "$normalizedPrefix/data-node/CLICKHOUSE_USER",
    "$normalizedPrefix/data-node/CLICKHOUSE_PASSWORD",
    "$normalizedPrefix/shared/REDIS_URL",
    "$normalizedPrefix/shared/KAFKA_BROKERS",
    "$normalizedPrefix/shared/CLICKHOUSE_DSN"
)

Write-Host "AWS identity: $($identity.Arn)"
Write-Host "Region: $Region"
Write-Host "Parameters planned: $($plannedNames.Count)"
$plannedNames | ForEach-Object { Write-Host " - $_" }

if (-not $Apply) {
    Write-Host "Dry run only. Re-run with -Apply after the foundation KMS key exists."
    exit 0
}
if ([string]::IsNullOrWhiteSpace($KmsKeyId)) {
    throw "-KmsKeyId is required with -Apply so production data-plane secrets use the reviewed customer-managed key."
}

Assert-Command -Name "openssl"
$temporaryRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
$temporaryDirectory = Join-Path $temporaryRoot ("livento-data-plane-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $temporaryDirectory | Out-Null

try {
    $caKeyPath = Join-Path $temporaryDirectory "ca.key"
    $caCertPath = Join-Path $temporaryDirectory "ca.crt"
    $serverKeyPath = Join-Path $temporaryDirectory "server.key"
    $serverCsrPath = Join-Path $temporaryDirectory "server.csr"
    $serverCertPath = Join-Path $temporaryDirectory "server.crt"
    $extensionsPath = Join-Path $temporaryDirectory "server.ext"
    [IO.File]::WriteAllText($extensionsPath, "subjectAltName=DNS:data.livento.internal`nextendedKeyUsage=serverAuth`nkeyUsage=digitalSignature,keyEncipherment`n", [Text.UTF8Encoding]::new($false))

    & openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out $caKeyPath
    if ($LASTEXITCODE -ne 0) { throw "Failed to generate the private CA key." }
    & openssl req -x509 -new -sha256 -key $caKeyPath -days 825 -subj "/CN=Livento Production Data Plane CA" -out $caCertPath
    if ($LASTEXITCODE -ne 0) { throw "Failed to generate the private CA certificate." }
    & openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072 -out $serverKeyPath
    if ($LASTEXITCODE -ne 0) { throw "Failed to generate the data-node server key." }
    & openssl req -new -sha256 -key $serverKeyPath -subj "/CN=data.livento.internal" -out $serverCsrPath
    if ($LASTEXITCODE -ne 0) { throw "Failed to generate the data-node certificate request." }
    & openssl x509 -req -sha256 -in $serverCsrPath -CA $caCertPath -CAkey $caKeyPath -CAcreateserial -days 397 -extfile $extensionsPath -out $serverCertPath
    if ($LASTEXITCODE -ne 0) { throw "Failed to sign the data-node certificate." }

    $redisPassword = Get-RandomBase64 -ByteCount 48
    $kafkaUsername = "livento"
    $kafkaPassword = Get-RandomBase64 -ByteCount 48
    $clickHouseUser = "livento_analytics"
    $clickHousePassword = Get-RandomBase64 -ByteCount 48
    $encodedRedisPassword = [Uri]::EscapeDataString($redisPassword)
    $encodedClickHousePassword = [Uri]::EscapeDataString($clickHousePassword)

    $parameters = [ordered]@{
        "$normalizedPrefix/data-node/TLS_CA_PEM" = @{ Value = [IO.File]::ReadAllText($caCertPath); Description = "Private CA used only for Livento production data-plane TLS." }
        "$normalizedPrefix/data-node/TLS_CERT_PEM" = @{ Value = [IO.File]::ReadAllText($serverCertPath); Description = "TLS certificate for data.livento.internal." }
        "$normalizedPrefix/data-node/TLS_KEY_PEM" = @{ Value = [IO.File]::ReadAllText($serverKeyPath); Description = "TLS private key for the Livento production data node." }
        "$normalizedPrefix/data-node/REDIS_PASSWORD" = @{ Value = $redisPassword; Description = "Redis production authentication secret." }
        "$normalizedPrefix/data-node/KAFKA_SASL_USERNAME" = @{ Value = $kafkaUsername; Description = "Kafka production SASL username." }
        "$normalizedPrefix/data-node/KAFKA_SASL_PASSWORD" = @{ Value = $kafkaPassword; Description = "Kafka production SASL password." }
        "$normalizedPrefix/data-node/KAFKA_CLUSTER_ID" = @{ Value = Get-RandomKafkaClusterId; Description = "Kafka KRaft cluster identifier." }
        "$normalizedPrefix/data-node/KAFKA_KEYSTORE_PASSWORD" = @{ Value = Get-RandomBase64 -ByteCount 48; Description = "Kafka TLS keystore password." }
        "$normalizedPrefix/data-node/CLICKHOUSE_USER" = @{ Value = $clickHouseUser; Description = "ClickHouse production application username." }
        "$normalizedPrefix/data-node/CLICKHOUSE_PASSWORD" = @{ Value = $clickHousePassword; Description = "ClickHouse production application password." }
        "$normalizedPrefix/shared/REDIS_URL" = @{ Value = "rediss://default:$encodedRedisPassword@data.livento.internal:6379/0"; Description = "Redis TLS connection URL consumed by Livento services." }
        "$normalizedPrefix/shared/KAFKA_BROKERS" = @{ Value = "data.livento.internal:9094"; Description = "Kafka TLS broker list consumed by Livento services." }
        "$normalizedPrefix/shared/CLICKHOUSE_DSN" = @{ Value = "clickhouse://$clickHouseUser`:$encodedClickHousePassword@data.livento.internal:9440/livento_analytics?secure=true"; Description = "ClickHouse TLS DSN consumed by analytics-service." }
    }

    foreach ($entry in $parameters.GetEnumerator()) {
        if ($PSCmdlet.ShouldProcess($entry.Key, "Store generated SecureString parameter")) {
            Write-SecureStringParameter -Name $entry.Key -Value $entry.Value.Value -Description $entry.Value.Description -TemporaryDirectory $temporaryDirectory
            Write-Host "Stored $($entry.Key)"
        }
    }
}
finally {
    $resolvedTemporaryDirectory = [IO.Path]::GetFullPath($temporaryDirectory)
    if ($resolvedTemporaryDirectory.StartsWith($temporaryRoot, [StringComparison]::OrdinalIgnoreCase) -and (Test-Path -LiteralPath $resolvedTemporaryDirectory)) {
        Get-ChildItem -LiteralPath $resolvedTemporaryDirectory -File -Recurse -ErrorAction SilentlyContinue | ForEach-Object {
            Remove-SensitiveFile -Path $_.FullName
        }
        Remove-Item -LiteralPath $resolvedTemporaryDirectory -Recurse -Force
    }
}

Write-Host "Data-plane secrets and TLS material were stored without printing their values."
