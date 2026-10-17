#!/usr/bin/env bash
# Disposable P0-FB-028 proof. Never reads service/operator credentials or touches
# existing database/container names. Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-028-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_028_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
log=$(mktemp)
cleanup() { docker rm -f "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=livento_028_verify -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d livento_028_verify >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
for migration in migrations/*.up.sql; do
  docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
done
# Runtime logins receive NO table-owner, scanner or other service membership.
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE ROLE platform_admin_test_reader LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$password';
CREATE ROLE platform_admin_test_auditor LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$password';
CREATE ROLE platform_admin_test_settings LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$password';
DO \$roles\$
DECLARE suffix text := left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
 EXECUTE format('GRANT %I TO platform_admin_test_reader', 'platform_admin_read_' || suffix);
 EXECUTE format('GRANT %I TO platform_admin_test_auditor', 'platform_admin_audit_' || suffix);
 EXECUTE format('GRANT %I TO platform_admin_test_settings', 'platform_admin_settings_' || suffix);
END \$roles\$;
INSERT INTO platform_admin_audit (route,outcome) VALUES ('unknown','denied');
SQL
# Down/up cycle of everything after 000050, newest first, then back up in order (000054 and 000055 included:
# a later route CHECK in 000055 must survive the cycle like the rest).
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000056_credit_command_rejection_fence.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000055_platform_admin_credit_commands.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000054_payos_credit_settlement.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000053_authoring_policy.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000052_platform_admin_business_metrics.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000051_platform_admin_read_model.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000051_platform_admin_read_model.up.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000052_platform_admin_business_metrics.up.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000053_authoring_policy.up.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000054_payos_credit_settlement.up.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000055_platform_admin_credit_commands.up.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000056_credit_command_rejection_fence.up.sql >/dev/null
retained=$(docker exec "$container" psql -X -U postgres -d livento_028_verify -Atc 'SELECT count(*) FROM platform_admin_audit')
test "$retained" = 1
export LIVENTO_028_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_TEST_READ_DATABASE_URL="postgres://platform_admin_test_reader:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_TEST_AUDIT_DATABASE_URL="postgres://platform_admin_test_auditor:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_TEST_SETTINGS_DATABASE_URL="postgres://platform_admin_test_settings:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_M4_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_GATEWAY_TEST=1
go test -race -count=1 -v ./cmd/platform-admin-service/... | tee "$log"
grep -q '^--- PASS: TestPlatformAdminPostgres ' "$log"
grep -q '^--- PASS: TestPlatformAdminGateway ' "$log"
grep -q '^--- PASS: TestAuthoringSettingsPostgres ' "$log"
grep -q '^--- PASS: TestTheRestrictedLoginCanRunTheWorkflowAndNothingElse ' "$log"
grep -q '^--- PASS: TestTheDatabaseRefusesRejectionAfterAReconcile ' "$log"
grep -q '^--- PASS: TestARejectionBlockedOnTheRowLockIsRefusedWhenTheReconcileCommitsFirst ' "$log"
grep -q '^--- PASS: TestARawReconcileEventSetsTheFenceAndBlocksRejection ' "$log"
grep -q '^--- PASS: TestOnlyOneUnresolvedCommandExistsPerTenantEvenWhenCreatedConcurrently ' "$log"
if grep -q -- '--- SKIP:' "$log"; then echo '028 proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL two-tenant aggregates, restricted roles, audit, flag-off and both runtime gateways; migration down/up preserves audit'
