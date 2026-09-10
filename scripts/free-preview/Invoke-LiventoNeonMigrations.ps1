[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [string]$DatabaseUrlFile,

    [Parameter(Mandatory)]
    [switch]$BackupConfirmed,

    [ValidateRange(1, 999)]
    [int]$TargetVersion = 34
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

function Assert-Command {
    param([Parameter(Mandatory)][string]$Name)

    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "Required command '$Name' was not found."
    }
}

function Invoke-Migrate {
    param([Parameter(Mandatory)][string[]]$Arguments)

    $previousErrorActionPreference = $ErrorActionPreference
    try {
        # Windows PowerShell promotes native stderr to ErrorRecord objects. The
        # migrate CLI legitimately writes "no migration" to stderr for a new
        # database, so inspect its exit code and captured output explicitly.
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

if (-not $BackupConfirmed) {
    throw "Create a Neon backup branch immediately before migration, then pass -BackupConfirmed."
}
if (-not (Test-Path -LiteralPath $DatabaseUrlFile -PathType Leaf)) {
    throw "Database URL file was not found: $DatabaseUrlFile"
}

Assert-Command -Name "migrate"

$repositoryRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$migrationPath = Join-Path $repositoryRoot "migrations"
$migrationSource = "file://migrations"
$databaseUrl = [IO.File]::ReadAllText((Resolve-Path -LiteralPath $DatabaseUrlFile)).Trim()

Push-Location -LiteralPath $repositoryRoot
try {
    if ($databaseUrl -notmatch '^postgres(?:ql)?://') {
        throw "The database URL is not a PostgreSQL URL."
    }
    if ($databaseUrl -match '://[^/]*-pooler\.') {
        throw "Use the Neon direct (non-pooled) connection URL for migrations. Keep the pooled URL for backend runtime traffic."
    }
    if ($databaseUrl -notmatch '(?:[?&])sslmode=(?:require|verify-full)(?:&|$)') {
        throw "The database URL must require TLS with sslmode=require or sslmode=verify-full."
    }

    Write-Host "Reading current Neon migration version (connection string is hidden)..."
    $currentResult = Invoke-Migrate -Arguments @(
        "-source", $migrationSource,
        "-database", $databaseUrl,
        "version"
    )
    $currentOutput = $currentResult.Output
    $currentExit = $currentResult.ExitCode
    $versionText = ($currentOutput | Out-String).Trim()
    $isEmptyDatabase = $versionText -match 'no migration'
    if ($currentExit -ne 0 -and -not $isEmptyDatabase) {
        throw "Unable to read migration version: $($currentOutput | Out-String)"
    }

    $currentVersion = 0
    if ($versionText -match '^(?<version>\d+)(?:\s+\(dirty\))?$') {
        $currentVersion = [int]$Matches.version
        if ($versionText -match '\(dirty\)') {
            throw "Database migration state is dirty at version $currentVersion. Stop and repair it before continuing."
        }
    }
    elseif (-not $isEmptyDatabase) {
        throw "Unexpected migration version output: $versionText"
    }

    if ($currentVersion -gt $TargetVersion) {
        throw "Database version $currentVersion is newer than supported target $TargetVersion."
    }

    $steps = $TargetVersion - $currentVersion
    if ($steps -gt 0) {
        Write-Host "Applying $steps migration(s): $currentVersion -> $TargetVersion..."
        $migrationResult = Invoke-Migrate -Arguments @(
            "-source", $migrationSource,
            "-database", $databaseUrl,
            "up", [string]$steps
        )
        $migrationOutput = $migrationResult.Output
        if ($migrationResult.ExitCode -ne 0) {
            throw "Migration failed: $($migrationOutput | Out-String)"
        }
    }
    else {
        Write-Host "Database is already at migration version $TargetVersion."
    }

    $verifiedResult = Invoke-Migrate -Arguments @(
        "-source", $migrationSource,
        "-database", $databaseUrl,
        "version"
    )
    $verifiedOutput = $verifiedResult.Output
    if ($verifiedResult.ExitCode -ne 0) {
        throw "Unable to verify migration version: $($verifiedOutput | Out-String)"
    }
    $verifiedText = ($verifiedOutput | Out-String).Trim()
    if ($verifiedText -ne [string]$TargetVersion) {
        throw "Expected migration version $TargetVersion, received '$verifiedText'."
    }

    Write-Host "Neon migration completed and verified at version $TargetVersion."
}
finally {
    Pop-Location
    $databaseUrl = $null
}
