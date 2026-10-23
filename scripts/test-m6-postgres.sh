#!/usr/bin/env bash
# Disposable M6 proof on real PostgreSQL: the merchant session history read (stream-service), including a non-owner
# login under row security. Never touches existing databases or containers. Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-m6-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_M6_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
log=$(mktemp)
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=livento_m6_verify -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d livento_m6_verify >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
for migration in migrations/*.up.sql; do
  docker exec -i "$container" psql -X -U postgres -d livento_m6_verify -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
done
# 000058 (history index) must survive a down/up cycle
docker exec -i "$container" psql -X -U postgres -d livento_m6_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000058_stream_sessions_history_index.down.sql >/dev/null
docker exec -i "$container" psql -X -U postgres -d livento_m6_verify -v ON_ERROR_STOP=1 --single-transaction < migrations/000058_stream_sessions_history_index.up.sql >/dev/null
export LIVENTO_M6_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_m6_verify?sslmode=disable"
(cd cmd/stream-service && go test -race -count=1 -v -run 'TestHistory' ./internal/repository) | tee "$log"
for t in TestHistoryDisplayTimeIgnoresFakeScheduleAtVietnamBoundary TestHistoryListsTheOwnTenantOnlyWithReasonsCreditsAndMissingDataAsNil TestHistorySummaryIsNilNotZeroWhenNothingIsMeasured \
  TestHistoryPagingIsStableWhileNewSessionsArrive TestHistoryStatusFilterAndWindowApplyToTheSummaryToo TestHistoryWorksForANonOwnerLoginUnderRowSecurity \
  TestHistoryCountsAStartedSessionWithoutAnEndAsDurationUnknown TestHistoryPageQueryCanUseTheHistoryIndex; do
  grep -q "^--- PASS: $t " "$log"
done
if grep -q -- '--- SKIP:' "$log"; then echo 'M6 proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL session history: tenant isolation, reasons, credit, missing data as null, stable paging, non-owner login under RLS'
