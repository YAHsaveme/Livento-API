#!/usr/bin/env bash
# Disposable M2 proof on real PostgreSQL: tenant profile + audit trail (tenant-service) and the Page-in-use
# disconnect guard (platform-connector-service). Never touches existing databases or containers.
# Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-m2-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_M2_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
log=$(mktemp)
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=livento_m2_verify -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d livento_m2_verify >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
psqlq() { docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 --single-transaction "$@" >/dev/null; }
for migration in migrations/*.up.sql; do
  psqlq -d livento_m2_verify < "$migration"
done
# 000057 must survive a down/up cycle (development rollback path) and stay additive.
psqlq -d livento_m2_verify < migrations/000057_tenant_profile_audit.down.sql
psqlq -d livento_m2_verify < migrations/000057_tenant_profile_audit.up.sql
# The connector's isolated suite insists on a loopback database named livento_webhook_test.
docker exec "$container" createdb -U postgres livento_webhook_test
export LIVENTO_M2_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_m2_verify?sslmode=disable"
export LIVENTO_WEBHOOK_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_webhook_test?sslmode=disable"
(cd cmd/tenant-service && go test -race -count=1 -v -run 'Profile|Audit|TestMemberChanges|TestAcceptingAnInvitation|TestRevokingNothing|TestRenamingAWorkspaceThatIsGone|TestReapplyingTheSameValue|TestMemberRemoval' ./internal/repository) | tee "$log"
for t in TestProfileSaveWritesOneAuditEventNamingOnlyChangedFields TestProfileAndAuditAreIsolatedPerTenant \
  TestAuditTrailIsAppendOnlyAndPages TestProfileSaveIsAtomicWithItsAuditEvent TestConcurrentProfileSavesKeepOneRowAndOneEventPerRealChange \
  TestMemberChangesAreAuditedInTheSameTransaction TestAcceptingAnInvitationAuditsWithTheTenantFoundInsideTheTransaction TestRevokingNothingWritesNoAuditEvent TestRenamingAWorkspaceThatIsGoneWritesNoAuditEvent TestReapplyingTheSameValue|TestMemberRemovalWritesNoAuditEvent; do
  grep -q "^--- PASS: $t " "$log"
done
(cd cmd/platform-connector-service && go test -race -count=1 -v -run 'TestPostgresDisconnect' ./internal/repository) | tee -a "$log"
grep -q '^--- PASS: TestPostgresDisconnectRefusesAPageThatALiveSessionUsesAndAuditsTheDisconnect ' "$log"
grep -q '^--- PASS: TestPostgresDisconnectWithoutAnActorWritesNoAuditEvent ' "$log"
if grep -q -- '--- SKIP:' "$log"; then echo 'M2 proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL tenant profile, append-only audit trail, per-tenant isolation, atomic save, Page-in-use guard'
