[CmdletBinding()]
param([switch]$Race)

$ErrorActionPreference = 'Stop'
$repositoryRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
Push-Location -LiteralPath $repositoryRoot
try {
    $formatFiles = @(gofmt -l ./pkg ./cmd)
    if ($LASTEXITCODE -ne 0) { throw 'gofmt failed' }
    if ($formatFiles.Count -gt 0) { throw "Files require gofmt: $($formatFiles -join ', ')" }
    python scripts/verify-repository-structure.py
    if ($LASTEXITCODE -ne 0) { throw 'Repository structure verification failed' }
    python scripts/verify-ai-contracts.py
    if ($LASTEXITCODE -ne 0) { throw 'AI contract verification failed' }
    python scripts/sync-runtime-operations-contract.py --check
    if ($LASTEXITCODE -ne 0) { throw 'OpenAPI bundle verification failed' }
    $modules = (Get-Content -LiteralPath 'go.work' | Select-String '^\s+\./').Line.Trim()
    foreach ($module in $modules) {
        Write-Host "Checking $module"
        $testArgs = @('test', '-count=1')
        if ($Race) { $testArgs += '-race' }
        & go @testArgs "$module/..."
        if ($LASTEXITCODE -ne 0) { throw "Tests failed in $module" }
        go vet "$module/..."
        if ($LASTEXITCODE -ne 0) { throw "Vet failed in $module" }
        # Libraries compile without -o; Go rejects an output directory when no main exists.
        $packageNames = @(go list -f '{{.Name}}' "$module/...")
        if ($LASTEXITCODE -ne 0) { throw "Package discovery failed in $module" }
        if ($packageNames -contains 'main') {
            # Single-main patterns otherwise emit a binary in the repository root.
            $buildDirectory = Join-Path $repositoryRoot "build/verification/$module"
            New-Item -ItemType Directory -Path $buildDirectory -Force | Out-Null
            go build -o $buildDirectory "$module/..."
        } else {
            go build "$module/..."
        }
        if ($LASTEXITCODE -ne 0) { throw "Build failed in $module" }
    }
    Write-Host "PASS: $($modules.Count) modules; structure, format, AI contracts, tests, vet and build."
} finally { Pop-Location }
