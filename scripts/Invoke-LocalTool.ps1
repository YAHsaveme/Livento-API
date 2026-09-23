<#
.SYNOPSIS
Run an explicitly selected, locally installed Livento development tool.
.DESCRIPTION
Does not install, auto-update, configure Codex, or start a tool automatically.
Defaults to --help. Tool arguments still determine the requested operation.
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('ocr', 'designmd', 'uipro', 'autoskills', 'chrome-devtools', 'chrome-devtools-mcp', 'bsk', 'obscura', 'weknora', 'specify', 'archify', 'uiux-search')]
    [string]$Tool,
    [string[]]$ToolArguments = @('--help'),
    [string]$ToolchainRoot = (Join-Path $env:USERPROFILE '.local\share\livento-toolchain')
)

$ErrorActionPreference = 'Stop'
$toolRoot = [IO.Path]::GetFullPath($ToolchainRoot)
$skillRoot = Join-Path $env:USERPROFILE '.codex\skills'
$prefixArguments = @()
switch ($Tool) {
    'bsk' { $executable = Join-Path $toolRoot 'releases\browserskill-release\cli-v0.3.0\bsk.exe' }
    'obscura' { $executable = Join-Path $toolRoot 'releases\obscura-release\v0.2.3\obscura.exe' }
    'weknora' { $executable = Join-Path $toolRoot 'bin\weknora.exe' }
    'specify' { $executable = Join-Path $toolRoot 'python\specify\Scripts\specify.exe' }
    'archify' {
        $executable = (Get-Command node -CommandType Application -ErrorAction Stop).Source
        $prefixArguments = @((Join-Path $skillRoot 'archify\bin\archify.mjs'))
    }
    'uiux-search' {
        $executable = Join-Path $toolRoot 'python\specify\Scripts\python.exe'
        $prefixArguments = @((Join-Path $skillRoot 'ui-ux-pro-max\scripts\search.py'))
    }
    default { $executable = Join-Path $toolRoot "npm\node_modules\.bin\$Tool.cmd" }
}
if (-not (Test-Path -LiteralPath $executable -PathType Leaf)) {
    throw "Local tool '$Tool' is not installed at its recorded path. See docs/architecture/local-toolchain-2026-09-22.vi.md."
}
foreach ($path in $prefixArguments) {
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { throw "Required skill entrypoint is missing: $path" }
}

# Process-only overrides: restore even when a tool fails. No user/global settings.
$overrides = @{
    OCR_NO_UPDATE = '1'
    CHROME_DEVTOOLS_MCP_NO_USAGE_STATISTICS = '1'
    CHROME_DEVTOOLS_MCP_NO_UPDATE_CHECKS = '1'
    ARCHIFY_UPDATE_CHECK_DISABLED = '1'
    PYTHONDONTWRITEBYTECODE = '1'
}
$previous = @{}
try {
    foreach ($name in $overrides.Keys) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $overrides[$name], 'Process')
    }
    if ($Tool -eq 'chrome-devtools-mcp') {
        $ToolArguments = @($ToolArguments) + @('--no-usage-statistics', '--no-performance-crux')
    }
    & $executable @prefixArguments @ToolArguments
    $toolExitCode = $LASTEXITCODE
} finally {
    foreach ($name in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process')
    }
}
if ($toolExitCode -ne 0) { throw "Local tool '$Tool' exited with code $toolExitCode." }
