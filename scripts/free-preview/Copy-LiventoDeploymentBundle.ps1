[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [ValidatePattern('^[A-Za-z0-9.-]+$')]
    [string]$Server,

    [string]$User = "ubuntu",

    [Parameter(Mandatory)]
    [string]$SshKeyPath
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

foreach ($commandName in @("ssh", "scp")) {
    if (-not (Get-Command $commandName -ErrorAction SilentlyContinue)) {
        throw "Required command '$commandName' was not found."
    }
}
if (-not (Test-Path -LiteralPath $SshKeyPath -PathType Leaf)) {
    throw "SSH private key was not found: $SshKeyPath"
}
if ($User -notmatch '^[A-Za-z_][A-Za-z0-9_-]*$') {
    throw "SSH user contains unsupported characters."
}

$source = (Resolve-Path (Join-Path $PSScriptRoot "..\..\deployments\free-preview")).Path
$key = (Resolve-Path -LiteralPath $SshKeyPath).Path
$destination = "$User@$Server"

& ssh -i $key -o IdentitiesOnly=yes $destination "mkdir -p ~/livento-deployment"
if ($LASTEXITCODE -ne 0) {
    throw "Unable to create the remote deployment directory."
}

& scp -i $key -o IdentitiesOnly=yes -r $source "${destination}:~/livento-deployment/"
if ($LASTEXITCODE -ne 0) {
    throw "Unable to copy the deployment bundle."
}

Write-Host "Deployment bundle copied without secrets."
Write-Host "Reconnect with:"
Write-Host "  ssh -i `"$key`" $destination"
Write-Host "Then run:"
Write-Host "  cd ~/livento-deployment/free-preview"
Write-Host "  chmod +x ./*.sh"
Write-Host "  sudo ./bootstrap-ubuntu.sh"
