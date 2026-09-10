[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('^i-[0-9a-f]{8,17}$')][string]$InstanceId,
    [ValidatePattern('^[a-z]{2}-[a-z]+-[0-9]+$')][string]$Region = "ap-northeast-2",
    [ValidatePattern('^/[A-Za-z0-9_.\-/]+$')][string]$ParameterPrefix = "/livento/prod/data-node",
    [ValidateRange(120, 3600)][int]$TimeoutSeconds = 900,
    [switch]$Apply
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$remoteScript = @'
#!/bin/bash
set -euo pipefail
umask 077

REGION="__REGION__"
PARAMETER_PREFIX="__PARAMETER_PREFIX__"
DATA_HOST="data.livento.internal"
SMOKE_DIR="/run/livento-smoke-$$"

case "$SMOKE_DIR" in
  /run/livento-smoke-[0-9]*) ;;
  *) echo "[FAIL] Unsafe smoke directory"; exit 1 ;;
esac

cleanup() {
  if [[ -d "$SMOKE_DIR" ]]; then
    find "$SMOKE_DIR" -type f -exec shred -u -- {} + 2>/dev/null || true
    rm -rf -- "$SMOKE_DIR"
  fi
}
trap cleanup EXIT
install -d -m 0700 "$SMOKE_DIR"

pass() { printf '[PASS] %s\n' "$1"; }
fail() { printf '[FAIL] %s\n' "$1"; exit 1; }

get_parameter_to_file() {
  local name="$1"
  local destination="$2"
  aws ssm get-parameter \
    --region "$REGION" \
    --name "$PARAMETER_PREFIX/$name" \
    --with-decryption \
    --query 'Parameter.Value' \
    --output text > "$destination"
  chmod 0600 "$destination"
}

systemctl is-active --quiet docker || fail "Docker service is not active"
mountpoint -q /srv/livento-data || fail "Persistent data volume is not mounted"
pass "Docker and persistent data volume are ready"

DATA_IP="$(getent ahostsv4 "$DATA_HOST" | awk 'NR == 1 { print $1 }')"
[[ -n "$DATA_IP" ]] || fail "Private data-plane DNS did not resolve"
IFS=. read -r octet1 octet2 _ _ <<< "$DATA_IP"
if [[ "$octet1" == "10" ]] || [[ "$octet1" == "192" && "$octet2" == "168" ]] || \
   [[ "$octet1" == "172" && "$octet2" -ge 16 && "$octet2" -le 31 ]]; then
  pass "Private data-plane DNS resolves to RFC1918 address"
else
  fail "Data-plane DNS resolved outside RFC1918 space"
fi

for container in livento-redis livento-kafka livento-clickhouse; do
  [[ "$(docker inspect --format '{{.State.Running}}' "$container" 2>/dev/null)" == "true" ]] || \
    fail "$container is not running"
  docker inspect --format '{{json .HostConfig.SecurityOpt}}' "$container" | \
    grep -q 'no-new-privileges:true' || fail "$container is missing no-new-privileges"
  docker inspect --format '{{json .HostConfig.CapDrop}}' "$container" | \
    grep -q 'ALL' || fail "$container does not drop all Linux capabilities"
  docker inspect --format '{{.Config.Image}}' "$container" | \
    grep -Eq '@sha256:[0-9a-f]{64}$' || fail "$container image is not pinned by digest"
done
pass "Data containers are running with pinned images and hardened privileges"

[[ "$(docker inspect --format '{{.HostConfig.ReadonlyRootfs}}' livento-redis)" == "true" ]] || \
  fail "Redis root filesystem is writable"
[[ "$(docker inspect --format '{{.HostConfig.ReadonlyRootfs}}' livento-clickhouse)" == "true" ]] || \
  fail "ClickHouse root filesystem is writable"
pass "Redis and ClickHouse root filesystems are read-only"

CA_FILE="/srv/livento-data/kafka/secrets/ca.crt"
CERT_FILE="/srv/livento-data/kafka/secrets/server.crt"
KEY_FILE="/srv/livento-data/kafka/secrets/server.key"
[[ "$(stat -c '%a' "$KEY_FILE")" == "600" ]] || fail "TLS private key permissions are not 0600"
openssl verify -CAfile "$CA_FILE" "$CERT_FILE" >/dev/null || fail "Server certificate does not chain to the private CA"
openssl x509 -checkend 2592000 -noout -in "$CERT_FILE" >/dev/null || fail "Server certificate expires within 30 days"
pass "Private certificate chain, lifetime and key permissions are valid"

probe_tls() {
  local port="$1"
  local output="$SMOKE_DIR/tls-$port.out"
  timeout 15 openssl s_client \
    -connect "$DATA_HOST:$port" \
    -servername "$DATA_HOST" \
    -verify_hostname "$DATA_HOST" \
    -verify_return_error \
    -CAfile "$CA_FILE" < /dev/null > "$output" 2>&1 || fail "TLS handshake failed on port $port"
  grep -q 'Verify return code: 0 (ok)' "$output" || fail "TLS verification failed on port $port"
}

probe_tls 6379
probe_tls 9094
probe_tls 9440
pass "Redis, Kafka and ClickHouse endpoints pass hostname-verified TLS"

NONCE="$(date +%s)-$$-$RANDOM"
docker exec --env LIVENTO_SMOKE_NONCE="$NONCE" livento-redis sh -ceu '
  password="$(sed -n "s/^requirepass //p" /etc/redis/tls/redis.conf)"
  export REDISCLI_AUTH="$password"
  key="livento:smoke:${LIVENTO_SMOKE_NONCE}"
  redis-cli --tls --cacert /etc/redis/tls/ca.crt --host data.livento.internal --port 6379 \
    SET "$key" "$LIVENTO_SMOKE_NONCE" EX 60 >/dev/null
  value="$(redis-cli --tls --cacert /etc/redis/tls/ca.crt --host data.livento.internal --port 6379 GET "$key")"
  [ "$value" = "$LIVENTO_SMOKE_NONCE" ]
  redis-cli --tls --cacert /etc/redis/tls/ca.crt --host data.livento.internal --port 6379 DEL "$key" >/dev/null
  unset REDISCLI_AUTH password value
' || fail "Redis authenticated write/read/delete roundtrip failed"
pass "Redis authenticated roundtrip succeeded"

KAFKA_CLIENT=/etc/kafka/secrets/client.properties
docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' livento-kafka | \
  grep -qx 'KAFKA_AUTO_CREATE_TOPICS_ENABLE=false' || fail "Kafka auto-topic creation is not disabled"
docker exec livento-kafka /opt/kafka/bin/kafka-topics.sh \
  --bootstrap-server "$DATA_HOST:9094" \
  --command-config "$KAFKA_CLIENT" \
  --create --if-not-exists --topic livento.platform.smoke \
  --partitions 1 --replication-factor 1 \
  --config cleanup.policy=delete --config retention.ms=3600000 >/dev/null

KAFKA_MESSAGE="livento-smoke-$NONCE"
printf '%s\n' "$KAFKA_MESSAGE" | docker exec -i livento-kafka \
  /opt/kafka/bin/kafka-console-producer.sh \
  --bootstrap-server "$DATA_HOST:9094" \
  --producer.config "$KAFKA_CLIENT" \
  --topic livento.platform.smoke >/dev/null

timeout 30 docker exec livento-kafka /opt/kafka/bin/kafka-console-consumer.sh \
  --bootstrap-server "$DATA_HOST:9094" \
  --consumer.config "$KAFKA_CLIENT" \
  --topic livento.platform.smoke \
  --from-beginning --timeout-ms 20000 > "$SMOKE_DIR/kafka-consume.out" 2>/dev/null || true
grep -Fqx "$KAFKA_MESSAGE" "$SMOKE_DIR/kafka-consume.out" || fail "Kafka authenticated produce/consume roundtrip failed"
pass "Kafka SASL_SSL roundtrip succeeded with explicit short-retention smoke topic"

cp "$CA_FILE" "$SMOKE_DIR/ca.crt"
cat > "$SMOKE_DIR/clickhouse-client.xml" <<'EOF'
<config>
  <secure>true</secure>
  <openSSL>
    <client>
      <loadDefaultCAFile>false</loadDefaultCAFile>
      <caConfig>/smoke/ca.crt</caConfig>
      <cacheSessions>true</cacheSessions>
      <disableProtocols>sslv2,sslv3,tlsv1,tlsv1_1</disableProtocols>
      <preferServerCiphers>true</preferServerCiphers>
      <verificationMode>strict</verificationMode>
      <invalidCertificateHandler>
        <name>RejectCertificateHandler</name>
      </invalidCertificateHandler>
    </client>
  </openSSL>
</config>
EOF
get_parameter_to_file CLICKHOUSE_USER "$SMOKE_DIR/clickhouse-user"
get_parameter_to_file CLICKHOUSE_PASSWORD "$SMOKE_DIR/clickhouse-password"
CLICKHOUSE_IMAGE="$(docker inspect --format '{{.Config.Image}}' livento-clickhouse)"
CLICKHOUSE_RESULT="$(docker run --rm --network host --read-only --user 0:0 \
  --tmpfs /tmp:rw,noexec,nosuid,size=32m \
  --security-opt no-new-privileges:true --cap-drop ALL \
  --volume "$SMOKE_DIR:/smoke:ro" \
  --entrypoint /bin/sh "$CLICKHOUSE_IMAGE" -ceu '
    clickhouse-client --config-file /smoke/clickhouse-client.xml \
      --secure --host data.livento.internal --port 9440 \
      --user "$(cat /smoke/clickhouse-user)" \
      --password "$(cat /smoke/clickhouse-password)" \
      --query "SELECT 1"
  ')" || fail "ClickHouse authenticated query failed"
[[ "$CLICKHOUSE_RESULT" == "1" ]] || fail "ClickHouse smoke query returned an unexpected result"
unset CLICKHOUSE_RESULT
pass "ClickHouse authenticated TLS query succeeded"

printf '[PASS] Livento production data-plane smoke test completed\n'
'@

$remoteScript = $remoteScript.Replace("__REGION__", $Region).Replace("__PARAMETER_PREFIX__", $ParameterPrefix)
$sha256 = [Security.Cryptography.SHA256]::Create()
try {
    $scriptHash = -join ($sha256.ComputeHash([Text.Encoding]::UTF8.GetBytes($remoteScript)) | ForEach-Object { $_.ToString("x2") })
}
finally {
    $sha256.Dispose()
}

if (-not $Apply) {
    Write-Host "DRY RUN: no SSM command was sent."
    Write-Host "Target instance: $InstanceId"
    Write-Host "Region: $Region"
    Write-Host "Remote script SHA-256: $scriptHash"
    Write-Host "Checks: private DNS, container hardening, TLS/expiry, Redis roundtrip, Kafka SASL_SSL roundtrip, ClickHouse TLS query."
    Write-Host "Re-run with -Apply only during an approved production change window."
    exit 0
}

if (-not (Get-Command aws -ErrorAction SilentlyContinue)) {
    throw "AWS CLI is required when -Apply is used."
}

$identityRaw = & aws sts get-caller-identity --region $Region --output json 2>&1
if ($LASTEXITCODE -ne 0) {
    throw "Unable to resolve the AWS deployment identity: $($identityRaw | Out-String)"
}
$identity = $identityRaw | ConvertFrom-Json
if ([string]$identity.Arn -match ':root$') {
    throw "Refusing to run an SSM smoke test with the AWS root identity."
}

$parameters = @{
    commands         = @($remoteScript)
    executionTimeout = @([string]$TimeoutSeconds)
} | ConvertTo-Json -Compress -Depth 4
$cloudWatchOutput = @{
    CloudWatchOutputEnabled  = $true
    CloudWatchLogGroupName   = "/livento/production/data-node"
} | ConvertTo-Json -Compress

$sendRaw = & aws ssm send-command `
    --region $Region `
    --instance-ids $InstanceId `
    --document-name AWS-RunShellScript `
    --comment "Livento data-plane smoke $scriptHash" `
    --timeout-seconds $TimeoutSeconds `
    --parameters $parameters `
    --cloud-watch-output-config $cloudWatchOutput `
    --query "Command.CommandId" `
    --output text 2>&1
if ($LASTEXITCODE -ne 0) {
    throw "Unable to send the SSM command: $($sendRaw | Out-String)"
}
$commandId = ([string]($sendRaw | Select-Object -Last 1)).Trim()
if ($commandId -notmatch '^[0-9a-f-]{36}$') {
    throw "AWS returned an invalid SSM command ID."
}

Write-Host "SSM command submitted: $commandId"
$deadline = [DateTimeOffset]::UtcNow.AddSeconds($TimeoutSeconds)
$terminalStates = @("Success", "Cancelled", "TimedOut", "Failed", "Cancelling")
$invocation = $null
do {
    Start-Sleep -Seconds 5
    $invocationRaw = & aws ssm get-command-invocation `
        --region $Region `
        --command-id $commandId `
        --instance-id $InstanceId `
        --output json 2>&1
    if ($LASTEXITCODE -ne 0) {
        $message = ($invocationRaw | Out-String)
        if ($message -match 'InvocationDoesNotExist' -and [DateTimeOffset]::UtcNow -lt $deadline) {
            continue
        }
        throw "Unable to read the SSM invocation: $message"
    }
    $invocation = $invocationRaw | ConvertFrom-Json
    Write-Host "SSM status: $($invocation.Status)"
} while (($terminalStates -notcontains [string]$invocation.Status) -and [DateTimeOffset]::UtcNow -lt $deadline)

if ($null -eq $invocation -or $terminalStates -notcontains [string]$invocation.Status) {
    throw "The SSM smoke test did not reach a terminal state within $TimeoutSeconds seconds."
}

if ($invocation.StandardOutputContent) {
    Write-Host ([string]$invocation.StandardOutputContent).Trim()
}
if ([string]$invocation.Status -ne "Success") {
    if ($invocation.StandardErrorContent) {
        Write-Error ([string]$invocation.StandardErrorContent).Trim()
    }
    throw "Livento data-plane smoke test failed with status $($invocation.Status)."
}

Write-Host "Livento data-plane smoke test passed. Command ID: $commandId"
