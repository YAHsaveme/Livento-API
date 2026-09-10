[CmdletBinding()]
param(
    [ValidateSet("Base", "Keda")]
    [string]$Mode = "Base"
)

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
$target = if ($Mode -eq "Keda") {
    Join-Path $repoRoot "deployments\k8s-overlays\keda"
} else {
    Join-Path $repoRoot "deployments\k8s"
}

if (-not (Get-Command kubectl -ErrorAction SilentlyContinue)) {
    throw "kubectl is required to render the autoscaling manifests."
}

$renderedLines = & kubectl kustomize $target 2>&1
if ($LASTEXITCODE -ne 0) {
    throw ($renderedLines -join [Environment]::NewLine)
}

$rendered = $renderedLines -join [Environment]::NewLine
$documents = $rendered -split "(?m)^---\s*$"
$hpas = @($documents | Where-Object { $_ -match "(?m)^kind: HorizontalPodAutoscaler\s*$" })
$scaledObjects = @($documents | Where-Object { $_ -match "(?m)^kind: ScaledObject\s*$" })
$deployments = @($documents | Where-Object { $_ -match "(?m)^kind: Deployment\s*$" })
$pdbs = @($documents | Where-Object { $_ -match "(?m)^kind: PodDisruptionBudget\s*$" })

$expectedHpaCount = if ($Mode -eq "Keda") { 11 } else { 13 }
$expectedScaledObjectCount = if ($Mode -eq "Keda") { 2 } else { 0 }

if ($hpas.Count -ne $expectedHpaCount) {
    throw "Expected $expectedHpaCount HPA resources, found $($hpas.Count)."
}
if ($scaledObjects.Count -ne $expectedScaledObjectCount) {
    throw "Expected $expectedScaledObjectCount ScaledObject resources, found $($scaledObjects.Count)."
}
if ($pdbs.Count -ne 12) {
    throw "Expected 12 PodDisruptionBudget resources, found $($pdbs.Count)."
}

$managedDeployments = @(
    "nginx",
    "auth-service",
    "tenant-service",
    "ai-host-service",
    "stream-service",
    "platform-connector-service",
    "ai-connector-service",
    "realtime-gateway",
    "usage-service",
    "analytics-service",
    "moderation-service",
    "audit-service",
    "customer-service"
)

foreach ($name in $managedDeployments) {
    $deployment = @($deployments | Where-Object { $_ -match "(?m)^  name: $([regex]::Escape($name))\s*$" })
    if ($deployment.Count -ne 1) {
        throw "Expected one Deployment named $name, found $($deployment.Count)."
    }
    if ($deployment[0] -match "(?m)^  replicas:\s*") {
        throw "Deployment $name declares replicas and can conflict with its autoscaler."
    }
    if ($deployment[0] -notmatch "(?m)^        resources:\s*$") {
        throw "Deployment $name has no container resource request/limit."
    }

    $nativeAutoscaler = @($hpas | Where-Object { $_ -match "(?m)^  name: $([regex]::Escape($name))\s*$" })
    $kedaAutoscaler = @($scaledObjects | Where-Object { $_ -match "(?m)^  name: $([regex]::Escape($name))\s*$" })
    if (($nativeAutoscaler.Count + $kedaAutoscaler.Count) -ne 1) {
        throw "Deployment $name must have exactly one autoscaler."
    }
}

$realtimeDeployment = @($deployments | Where-Object { $_ -match "(?m)^  name: realtime-gateway\s*$" })[0]
if ($realtimeDeployment -notmatch "(?m)^\s+path: /readyz\s*$") {
    throw "Realtime readiness probe must use /readyz."
}
if ($realtimeDeployment -notmatch "(?m)^\s+path: /healthz\s*$") {
    throw "Realtime liveness probe must use /healthz."
}

if ($rendered -notmatch "REALTIME_KAFKA_GROUP_SCOPE") {
    throw "Realtime per-instance Kafka group configuration is missing."
}
if ($rendered -notmatch "matchLabelKeys:") {
    throw "Topology spread does not isolate each Deployment revision."
}
if ($rendered -notmatch "name: livento-allow-metrics-scraping") {
    throw "Metrics scraping NetworkPolicy is missing."
}
if ($Mode -eq "Keda") {
    foreach ($scaledObject in $scaledObjects) {
        if ($scaledObject -notmatch "(?m)^  namespace: livento\s*$") {
            throw "Every KEDA ScaledObject must be scoped to the livento namespace."
        }
        if ($scaledObject -notmatch "(?m)^    type: kafka\s*$") {
            throw "Every KEDA ScaledObject must include a Kafka lag trigger."
        }
    }
}

Write-Host "Autoscaling manifests are valid for mode $Mode."
Write-Host "HPA: $($hpas.Count); ScaledObject: $($scaledObjects.Count); PDB: $($pdbs.Count); managed Deployments: $($managedDeployments.Count)."
