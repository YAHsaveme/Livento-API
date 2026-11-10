#!/usr/bin/env bash
# Disposable P0-FB-010 proof on real PostgreSQL for stream-service (media join, egress ledger, go-live lock tests).
# The tests refuse a superuser and need the login to be the NON-superuser CREATEROLE OWNER of the tables, so the
# migrations must run AS that role. Migrating as a superuser leaves a superuser-owned schema and the tests then
# fail with "SET ROLE <scanner> succeeded" or empty-cleanup-work messages. The database name must be
# livento_p010_test and fresh per run. Never touches existing databases or containers.
# Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-p010-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_P010_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
log=$(mktemp)
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=postgres -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE ROLE p010_owner LOGIN NOSUPERUSER NOBYPASSRLS CREATEROLE PASSWORD '$password';
CREATE ROLE p010_migrator LOGIN SUPERUSER;
CREATE DATABASE livento_p010_test OWNER p010_migrator;
SQL
# Migrations 000089+ look up other roles' grants through information_schema, which a non-superuser migrator cannot see,
# so a throwaway superuser migrates and then hands every object (the scanner functions get their EXECUTE grant explicitly) to the non-superuser owner.
for migration in migrations/*.up.sql; do
  docker exec -i "$container" psql -X -U p010_migrator -d livento_p010_test -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
done
docker exec -i "$container" psql -X -U p010_migrator -d livento_p010_test -v ON_ERROR_STOP=1 >/dev/null <<SQL
REASSIGN OWNED BY p010_migrator TO p010_owner;
GRANT EXECUTE ON FUNCTION public.p0_media_work_v1(integer), public.p0_egress_due_v1(integer) TO p010_owner WITH GRANT OPTION;
SQL
export LIVENTO_P010_TEST_DATABASE_URL="postgres://p010_owner:$password@127.0.0.1:$port/livento_p010_test?sslmode=disable"
(cd cmd/stream-service && go test ${LIVENTO_GO_TEST_RACE--race} -count=1 -v ./internal/repository) | tee "$log"
for t in TestEgressDueFunctionListsOnlyDueTerminalSessionsForBothRoles TestEgressLedgerTenantIsolationForBothRoles TestP0MediaRepositoryWorkAndClassification TestP0MediaScanSettingGrantsNothingToOrdinaryRoles TestP0MediaWorkRotatesWhenBacklogExceedsBatch; do
  grep -q "^--- PASS: $t " "$log"
done
echo 'PASS: real PostgreSQL P0 media join and egress ledger as owner and non-owner roles'
