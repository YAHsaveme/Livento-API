#!/usr/bin/env bash
# Disposable M8 proof: tenant and viewer data erasure on FAKE data in a throwaway PostgreSQL (all migrations applied).
# Never touches an existing database. Requires Docker and openssl, or set ERASURE_TEST_PSQL_URL to a DISPOSABLE
# database (with all migrations applied and nothing else in it) and a local psql client.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
A=aaaaaaaa-0000-4000-8000-00000000000a

container=""
if [ -z "${ERASURE_TEST_PSQL_URL:-}" ]; then
  container="livento-m8-verify-$(openssl rand -hex 6)"
  password=$(openssl rand -hex 24)
  image="${LIVENTO_M8_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
  trap 'docker rm -fv "$container" >/dev/null 2>&1 || true' EXIT
  docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=livento_m8_verify "$image" >/dev/null
  ready=false
  for _ in $(seq 1 60); do
    if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d livento_m8_verify >/dev/null 2>&1; then ready=true; break; fi
    sleep 1
  done
  [ "$ready" = true ] || { echo 'isolated PostgreSQL startup failed' >&2; exit 1; }
  for migration in migrations/*.up.sql; do
    docker exec -i "$container" psql -X -U postgres -d livento_m8_verify -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
  done
fi

# run_sql <file> [psql args...]: the file is fed through stdin so it works inside the container too
run_sql() {
  local file=$1; shift
  if [ -n "$container" ]; then
    docker exec -i "$container" psql -X -U postgres -d livento_m8_verify -v ON_ERROR_STOP=1 "$@" -f - < "$file"
  else
    psql -X "$ERASURE_TEST_PSQL_URL" -v ON_ERROR_STOP=1 "$@" -f - < "$file"
  fi
}
q() {
  if [ -n "$container" ]; then docker exec -i "$container" psql -X -U postgres -d livento_m8_verify -v ON_ERROR_STOP=1 -Atc "$1"
  else psql -X "$ERASURE_TEST_PSQL_URL" -v ON_ERROR_STOP=1 -Atc "$1"; fi
}
expect_fail() { if "$@" >/dev/null 2>&1; then echo "EXPECTED FAILURE did not happen: $*" >&2; exit 1; fi; }

run_sql scripts/ops/testdata/erasure-seed.sql >/dev/null

echo "== guards"
expect_fail run_sql scripts/ops/erase-tenant.sql -v tenant="$A" -v operator=test                      # no confirm
expect_fail run_sql scripts/ops/erase-tenant.sql -v tenant="$A" -v operator=test -v confirm=nope      # wrong confirm
expect_fail run_sql scripts/ops/erase-tenant.sql -v tenant=11111111-1111-4111-8111-111111111111 -v operator=test -v confirm=ERASE # no such tenant
q "UPDATE stream_sessions SET status='live' WHERE tenant_id='$A'" >/dev/null
expect_fail run_sql scripts/ops/erase-tenant.sql -v tenant="$A" -v operator=test -v confirm=ERASE     # session in progress
q "UPDATE stream_sessions SET status='ended' WHERE tenant_id='$A'" >/dev/null
[ "$(q "SELECT count(*) FROM platform_connections WHERE tenant_id='$A'")" = 1 ] || { echo 'a refused run changed data' >&2; exit 1; }

echo "== viewer erasure"
expect_fail run_sql scripts/ops/erase-viewer.sql -v tenant="$A" -v viewer=ab -v operator=test -v confirm=ERASE   # too short
run_sql scripts/ops/erase-viewer.sql -v tenant="$A" -v viewer=viewer-A -v operator=test -v confirm=ERASE >/dev/null
[ "$(q "SELECT count(*) FROM viewer_profiles WHERE tenant_id='$A'")" = 0 ]
[ "$(q "SELECT count(*) FROM stream_chat_events WHERE tenant_id='$A'")" = 0 ]
[ "$(q "SELECT count(*) FROM facebook_comment_quarantine WHERE tenant_id='$A'")" = 0 ]
[ "$(q "SELECT message FROM platform_comment_inbox WHERE tenant_id='$A'")" = '[đã xóa]' ]
[ "$(q "SELECT author_id FROM moderation_queue_items WHERE tenant_id='$A'")" = erased ]
[ "$(q "SELECT count(*) FROM platform_connections WHERE tenant_id='$A'")" = 1 ]   # the viewer script never touches the connection
# AI payloads, stored webhook events: the viewer's are redacted, the decoy (no viewer id in it) is untouched
[ "$(q "SELECT count(*) FROM ai_requests WHERE tenant_id='$A' AND request_payload = '{\"redacted\": true}'::jsonb")" = 1 ]
[ "$(q "SELECT count(*) FROM ai_requests WHERE tenant_id='$A' AND request_payload->>'author' = 'someone-else'")" = 1 ]
[ "$(q "SELECT count(*) FROM ai_responses WHERE tenant_id='$A' AND payload = '{\"redacted\": true}'::jsonb")" = 1 ]
[ "$(q "SELECT count(*) FROM webhook_events WHERE tenant_id='$A' AND raw_payload = '{\"redacted\": true}'::jsonb")" = 1 ]
# a wildcard viewer id matches literally: '%' must not redact the decoy or anything else
run_sql scripts/ops/erase-viewer.sql -v tenant="$A" -v viewer='someone%' -v operator=test -v confirm=ERASE >/dev/null
[ "$(q "SELECT count(*) FROM ai_requests WHERE tenant_id='$A' AND request_payload->>'author' = 'someone-else'")" = 1 ]


echo "== tenant erasure"
run_sql scripts/ops/erase-tenant.sql -v tenant="$A" -v operator=test -v confirm=ERASE >/dev/null
expect_fail run_sql scripts/ops/erase-tenant.sql -v tenant="$A" -v operator=test -v confirm=ERASE   # already erased
run_sql scripts/ops/testdata/erasure-assert.sql >/dev/null
echo 'PASS: tenant and viewer erasure on fake data: guards, retained records, anonymization, tenant B untouched'
