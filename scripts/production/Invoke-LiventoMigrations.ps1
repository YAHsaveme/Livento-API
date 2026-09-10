[CmdletBinding(SupportsShouldProcess)]
param(
    [string]$Region = "ap-northeast-2",
    [string]$DatabaseParameterName = "/livento/prod/shared/DATABASE_URL",
    [int]$TargetVersion = 34,
    [switch]$SnapshotConfirmed
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Invoke-Migrate {
    param([Parameter(Mandatory)][string[]]$Arguments)

    $previousErrorActionPreference = $ErrorActionPreference
    try {
        $ErrorActionPreference = "Continue"
        $output = & migrate @Arguments 2>&1
        $exitCode = $LASTEXITCODE
    }
    finally {
        $ErrorActionPreference = $previousErrorActionPreference
    }

    [pscustomobject]@{
        Output   = @($output | ForEach-Object { $_.ToString() })
        ExitCode = $exitCode
    }
}

if ($TargetVersion -ne 34) {
    throw "This guarded release script is pinned to migration version 34."
}
if (-not $SnapshotConfirmed) {
    throw "Refusing to migrate production without -SnapshotConfirmed. Create and verify an RDS snapshot first."
}
if (-not (Get-Command aws -ErrorAction SilentlyContinue)) {
    throw "AWS CLI was not found."
}
if (-not (Get-Command migrate -ErrorAction SilentlyContinue)) {
    throw "golang-migrate CLI was not found."
}

$identityRaw = & aws sts get-caller-identity --output json 2>&1
if ($LASTEXITCODE -ne 0) {
    throw "Authenticate with the approved production migration role first."
}
$identity = $identityRaw | ConvertFrom-Json
if ([string]$identity.Arn -match ":root$") {
    throw "Refusing to run production migrations with the AWS account root identity."
}

$repositoryRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$migrationPath = Join-Path $repositoryRoot "migrations"
$migrationSource = "file://migrations"
foreach ($version in 20..34) {
    $pattern = "{0:D6}_*.up.sql" -f $version
    if (-not (Get-ChildItem -LiteralPath $migrationPath -Filter $pattern -File)) {
        throw "Required migration $version was not found in $migrationPath."
    }
}

$databaseUrl = & aws ssm get-parameter `
    --region $Region `
    --name $DatabaseParameterName `
    --with-decryption `
    --query "Parameter.Value" `
    --output text 2>&1
if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($databaseUrl)) {
    throw "Unable to load DATABASE_URL from $DatabaseParameterName."
}

Push-Location -LiteralPath $repositoryRoot
try {
    if ($PSCmdlet.ShouldProcess("production database", "Migrate schema to version $TargetVersion")) {
        Write-Host "Applying migrations up to version $TargetVersion. DATABASE_URL will not be printed."
        $migrationResult = Invoke-Migrate -Arguments @(
            "-source", $migrationSource,
            "-database", $databaseUrl,
            "goto", [string]$TargetVersion
        )
        if ($migrationResult.ExitCode -ne 0) {
            throw "Migration command failed."
        }

        $versionResult = Invoke-Migrate -Arguments @(
            "-source", $migrationSource,
            "-database", $databaseUrl,
            "version"
        )
        $versionOutput = $versionResult.Output
        if ($versionResult.ExitCode -ne 0) {
            throw "Unable to verify the migration version."
        }
        if (($versionOutput | Out-String).Trim() -notmatch ("^" + [regex]::Escape([string]$TargetVersion) + "(\s|$)")) {
            throw "Migration verification failed: expected version $TargetVersion."
        }
        Write-Host "Verified production schema version $TargetVersion."
    }
}
finally {
    Pop-Location
    $databaseUrl = $null
}
