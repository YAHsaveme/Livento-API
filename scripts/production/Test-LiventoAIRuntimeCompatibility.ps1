[CmdletBinding()]
param(
    [string]$AIRuntimeRepository,
    [string]$ManifestPath
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$repositoryRoot = Resolve-Path (Join-Path $PSScriptRoot "..\..")
if ([string]::IsNullOrWhiteSpace($ManifestPath)) {
    $ManifestPath = Join-Path $repositoryRoot "docs\architecture\ai-runtime-compatibility.json"
}
if ([string]::IsNullOrWhiteSpace($AIRuntimeRepository)) {
    $AIRuntimeRepository = Join-Path (Split-Path $repositoryRoot -Parent) "ai-livestream-commerce-vn"
}

$failures = [Collections.Generic.List[string]]::new()

function Add-CompatibilityCheck {
    param(
        [Parameter(Mandatory)][string]$Name,
        [Parameter(Mandatory)][bool]$Passed,
        [string]$Detail = ""
    )

    if ($Passed) {
        Write-Host "[PASS] $Name"
        return
    }

    Write-Host "[FAIL] $Name $Detail"
    $failures.Add($Name)
}

if (-not (Test-Path -LiteralPath $ManifestPath -PathType Leaf)) {
    throw "AI Runtime compatibility manifest does not exist: $ManifestPath"
}
if (-not (Test-Path -LiteralPath $AIRuntimeRepository -PathType Container)) {
    throw "AI Runtime repository does not exist: $AIRuntimeRepository"
}

$manifest = Get-Content -Raw -Encoding UTF8 -LiteralPath $ManifestPath | ConvertFrom-Json
$aiRepository = (Resolve-Path -LiteralPath $AIRuntimeRepository).Path

$gitDirectory = Join-Path $aiRepository ".git"
Add-CompatibilityCheck -Name "AI Runtime source is a Git repository" `
    -Passed (Test-Path -LiteralPath $gitDirectory)

$head = (& git -C $aiRepository rev-parse HEAD 2>&1 | Out-String).Trim()
Add-CompatibilityCheck -Name "AI Runtime commit matches the reviewed compatibility manifest" `
    -Passed ($LASTEXITCODE -eq 0 -and $head -eq [string]$manifest.source.commit) `
    -Detail "expected $($manifest.source.commit), received $head"

$status = (& git -C $aiRepository status --porcelain=v1 --untracked-files=all 2>&1 | Out-String).Trim()
Add-CompatibilityCheck -Name "AI Runtime working tree remains read-only and clean" `
    -Passed ($LASTEXITCODE -eq 0 -and [string]::IsNullOrWhiteSpace($status)) `
    -Detail "source tree contains local changes"

$openAPIPath = Join-Path $aiRepository ([string]$manifest.source.openapi_path)
if (Test-Path -LiteralPath $openAPIPath -PathType Leaf) {
    $openAPIHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $openAPIPath).Hash.ToLowerInvariant()
    Add-CompatibilityCheck -Name "AI Runtime OpenAPI hash matches the reviewed contract" `
        -Passed ($openAPIHash -eq [string]$manifest.source.openapi_sha256) `
        -Detail "expected $($manifest.source.openapi_sha256), received $openAPIHash"

    $openAPI = Get-Content -Raw -Encoding UTF8 -LiteralPath $openAPIPath | ConvertFrom-Json
    foreach ($route in $manifest.required_upstream_routes) {
        $routeParts = ([string]$route).Split(" ", 2, [StringSplitOptions]::RemoveEmptyEntries)
        if ($routeParts.Count -ne 2 -or -not $routeParts[1].StartsWith("/api/")) {
            continue
        }
        $method = $routeParts[0].ToLowerInvariant()
        $routePath = $routeParts[1]
        $pathProperty = $openAPI.paths.PSObject.Properties[$routePath]
        $present = $null -ne $pathProperty -and $pathProperty.Value.PSObject.Properties.Name -contains $method
        Add-CompatibilityCheck -Name "AI Runtime OpenAPI route $route" -Passed $present
    }
}
else {
    Add-CompatibilityCheck -Name "AI Runtime OpenAPI document exists" -Passed $false -Detail $openAPIPath
}

foreach ($assertion in $manifest.source_assertions) {
    $sourcePath = Join-Path $aiRepository ([string]$assertion.path)
    if (-not (Test-Path -LiteralPath $sourcePath -PathType Leaf)) {
        Add-CompatibilityCheck -Name "AI Runtime source assertion file exists: $($assertion.path)" `
            -Passed $false
        continue
    }

    $content = Get-Content -Raw -Encoding UTF8 -LiteralPath $sourcePath
    foreach ($requiredText in $assertion.contains_all) {
        $needle = [string]$requiredText
        Add-CompatibilityCheck -Name "AI Runtime invariant $($assertion.path): $needle" `
            -Passed $content.Contains($needle)
    }
}

if ($failures.Count -gt 0) {
    Write-Host ""
    Write-Host "AI Runtime compatibility failed with $($failures.Count) blocking check(s)."
    exit 1
}

Write-Host ""
Write-Host "AI Runtime compatibility passed for commit $head. No AI Runtime files were modified."
