#!/usr/bin/env bash
# Disposable proof of the script preparation store (migration 000117, ai-connector-service) on real PostgreSQL:
# atomic generation (3) and part (10) budgets under 20 parallel requests, replay without re-spending, tenant scoping,
# adopt-on-read from the legacy ai_runtime_sessions.metadata keys, RLS with a NOSUPERUSER NOBYPASSRLS non-owner role,
# a 000117 down/up round trip that keeps existing rows, and script-first authoring (a draft stream with no ai_runtime_sessions row).
# Never touches existing databases or containers. Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-script-prep-verify-$(openssl rand -hex 6)"
pw=$(openssl rand -hex 24)
image="${LIVENTO_SCRIPT_PREP_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
# The LIVENTO_019_TEST_* helpers only accept a loopback livento_019_* database.
db=livento_019_script_prep
log=$(mktemp)
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$pw" -e POSTGRES_DB="$db" -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d "$db" >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | head -n1 | awk -F: '{print $NF}' | tr -d '\r')
psqlq() { docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 --single-transaction "$@" >/dev/null; }
psqlv() { docker exec "$container" psql -X -U postgres -d "$db" -Atc "$1"; }
dsn() { printf '%s://%s:%s@127.0.0.1:%s/%s?sslmode=disable' postgres "$1" "$pw" "$port" "$db"; }
for migration in migrations/*.up.sql; do
  psqlq -d "$db" < "$migration"
done
# 000117 must survive a down/up cycle (development rollback path) and stay additive; up is re-runnable.
psqlq -d "$db" < migrations/000117_session_script_preparation.down.sql
test "$(psqlv "SELECT to_regclass('public.session_script_preparation') IS NULL")" = t
psqlq -d "$db" < migrations/000117_session_script_preparation.up.sql
psqlq -d "$db" < migrations/000117_session_script_preparation.up.sql
# Down keeps the table when it holds a row (live budgets are not recoverable), then up must apply over it.
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 >/dev/null <<'SQL'
INSERT INTO users (id, email, password_hash) VALUES ('00000000-0000-4000-8000-000000000001', 'sp@verify.test', 'test');
INSERT INTO tenants (id, name, slug, created_by) VALUES ('00000000-0000-4000-8000-000000000002', 'T', 'sp-verify', '00000000-0000-4000-8000-000000000001');
INSERT INTO ai_hosts (id, tenant_id, name) VALUES ('00000000-0000-4000-8000-000000000003', '00000000-0000-4000-8000-000000000002', 'host');
INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ('00000000-0000-4000-8000-000000000004', '00000000-0000-4000-8000-000000000003', '00000000-0000-4000-8000-000000000002', 1, 'active');
INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at)
  VALUES ('00000000-0000-4000-8000-000000000005', '00000000-0000-4000-8000-000000000002', '00000000-0000-4000-8000-000000000003', '00000000-0000-4000-8000-000000000004', 'sp', 'account-1', 'draft', now(), now() + interval '2 hours');
INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ('00000000-0000-4000-8000-000000000002', '00000000-0000-4000-8000-000000000005', '{"merchant_generation_budget":{"used":2}}');
SQL
psqlq -d "$db" < migrations/000117_session_script_preparation.down.sql
test "$(psqlv "SELECT state #>> '{merchant_generation_budget,used}' FROM session_script_preparation")" = 2
psqlq -d "$db" < migrations/000117_session_script_preparation.up.sql
test "$(psqlv "SELECT count(*) FROM session_script_preparation")" = 1
psqlv "DELETE FROM session_script_preparation WHERE tenant_id = '00000000-0000-4000-8000-000000000002'" > /dev/null
test "$(psqlv "SELECT count(*) FROM session_script_preparation")" = 0
# sp_owner stands for the service role: it owns ai_runtime_sessions and the new table (RLS is ENABLE, not FORCE), as in
# production. sp_app is neither superuser, BYPASSRLS nor owner: every statement it runs must pass the policy.
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE ROLE sp_owner LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$pw';
CREATE ROLE sp_app LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$pw';
GRANT USAGE ON SCHEMA public TO sp_owner, sp_app;
ALTER TABLE ai_runtime_sessions OWNER TO sp_owner;
ALTER TABLE session_script_preparation OWNER TO sp_owner;
GRANT SELECT, INSERT, UPDATE ON session_script_preparation TO sp_app;
-- Script-first authoring reads the stream (status, host, config, cast) as the service role, which owns those tables in production too.
ALTER TABLE stream_sessions OWNER TO sp_owner;
ALTER TABLE ai_hosts OWNER TO sp_owner;
ALTER TABLE ai_host_configs OWNER TO sp_owner;
ALTER TABLE stream_session_cast_members OWNER TO sp_owner;
SQL
# Nothing is open to PUBLIC.
test "$(psqlv "SELECT has_table_privilege('public', 'session_script_preparation', 'SELECT')")" = f
export LIVENTO_019_TEST_DATABASE_URL="$(dsn postgres)"
export LIVENTO_019_TEST_OWNER_DATABASE_URL="$(dsn sp_owner)"
export LIVENTO_019_TEST_APP_DATABASE_URL="$(dsn sp_app)"
(cd cmd/ai-connector-service && go test -race -count=1 -v -run '^(TestScriptPreparationPostgres|TestAuthoringBudgetsAtomicAndScoped|TestPartRefundAtomicIdempotentAndBounded|TestPartReserveKeepsRefundBookkeeping|TestMergeMerchantGenerationIfIsCompareAndSet)' ./internal/repository) | tee "$log"
# Every test of the new suite is required, never silently filtered out.
required=$(grep -ho '^func TestScriptPreparationPostgres[A-Za-z0-9]*' cmd/ai-connector-service/internal/repository/postgres_script_preparation_integration_test.go cmd/ai-connector-service/internal/repository/postgres_script_first_integration_test.go | awk '{print $2}')
test -n "$required"
for t in $required TestAuthoringBudgetsAtomicAndScoped TestPartRefundAtomicIdempotentAndBounded TestPartReserveKeepsRefundBookkeeping \
  TestMergeMerchantGenerationIfIsCompareAndSet; do
  grep -q "^--- PASS: $t " "$log" || { echo "required proof absent: $t" >&2; exit 1; }
done
if grep -q -- '--- SKIP:' "$log"; then echo 'script preparation proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL script preparation store - atomic budgets under parallel requests, replay, tenant scoping, adopt-on-read from legacy metadata, RLS with a restricted non-owner role, 000117 down/up keeping rows'
