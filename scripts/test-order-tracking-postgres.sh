#!/usr/bin/env bash
# Disposable proof of "chốt qua comment" (migration 000097, ai-connector-service) on real PostgreSQL: dedupe under
# 100 parallel deliveries, people/repeat/quantity-change, hidden authors counted as comments, RLS tenant isolation
# with a NOSUPERUSER NOBYPASSRLS non-owner app role, TTL/retention purge, and a 000097 down/up round trip.
# Never touches existing databases or containers. Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-order-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_ORDER_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
db=livento_order_verify
log=$(mktemp)
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB="$db" -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d "$db" >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
psqlq() { docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 --single-transaction "$@" >/dev/null; }
for migration in migrations/*.up.sql; do
  psqlq -d "$db" < "$migration"
done
# 000119 (comment text column) is additive on top of 000118: rolling back drops only the column, applying twice is a no-op.
col() { docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT count(*) FROM information_schema.columns WHERE table_name='order_intent_closers' AND column_name='comment_text'"; }
test "$(col)" = 1
psqlq -d "$db" < migrations/000119_order_closer_comment_text.down.sql
test "$(col)" = 0
psqlq -d "$db" < migrations/000119_order_closer_comment_text.up.sql
psqlq -d "$db" < migrations/000119_order_closer_comment_text.up.sql
test "$(col)" = 1
psqlq -d "$db" < migrations/000119_order_closer_comment_text.down.sql
# 000120 (video offset column) is additive the same way.
col120() { docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT count(*) FROM information_schema.columns WHERE table_name='order_intent_closers' AND column_name='video_offset_seconds'"; }
test "$(col120)" = 1
psqlq -d "$db" < migrations/000120_order_closer_video_offset.down.sql
test "$(col120)" = 0
psqlq -d "$db" < migrations/000120_order_closer_video_offset.up.sql
psqlq -d "$db" < migrations/000120_order_closer_video_offset.up.sql
test "$(col120)" = 1
psqlq -d "$db" < migrations/000120_order_closer_video_offset.down.sql
# 000118 (who closed) depends on the 000097 tables, so it rolls back first and comes back last. Its down keeps rows and drops
# an empty table; its up is re-runnable. 000097 must survive a down/up cycle too (development rollback path) and stay additive.
psqlq -d "$db" < migrations/000118_order_closer_identity.down.sql
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT to_regclass('public.order_intent_closers') IS NULL")" = t
psqlq -d "$db" < migrations/000118_order_closer_identity.up.sql
psqlq -d "$db" < migrations/000118_order_closer_identity.down.sql
# 000097 round trip (000118 is down, see above).
psqlq -d "$db" < migrations/000097_order_comment_tracking.down.sql
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT to_regclass('public.order_intent_results') IS NULL")" = t
psqlq -d "$db" < migrations/000097_order_comment_tracking.up.sql
psqlq -d "$db" < migrations/000097_order_comment_tracking.up.sql
psqlq -d "$db" < migrations/000118_order_closer_identity.up.sql
psqlq -d "$db" < migrations/000118_order_closer_identity.up.sql
psqlq -d "$db" < migrations/000119_order_closer_comment_text.up.sql
psqlq -d "$db" < migrations/000120_order_closer_video_offset.up.sql
# The application login is neither superuser, BYPASSRLS nor table owner: every statement must pass RLS.
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE ROLE order_app LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$password';
GRANT USAGE ON SCHEMA public TO order_app;
GRANT SELECT ON stream_sessions, stream_session_products, product_catalog_items TO order_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON session_order_settings, session_order_codes, order_intent_results, order_intent_claims, order_intent_stats, order_intent_closers TO order_app;
GRANT EXECUTE ON FUNCTION order_tracking_sweep_v1(timestamptz) TO order_app;
SQL
# EXECUTE is not open to PUBLIC.
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT has_function_privilege('public', 'order_tracking_sweep_v1(timestamptz)', 'EXECUTE')")" = f
export LIVENTO_ORDER_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/$db?sslmode=disable"
export LIVENTO_ORDER_TEST_APP_DATABASE_URL="postgres://order_app:$password@127.0.0.1:$port/$db?sslmode=disable"
(cd cmd/ai-connector-service && go test -race -count=1 -v -run '^TestOrderTrackingPostgres' ./internal/repository) | tee "$log"
for t in TestOrderTrackingPostgresSettingsLifecycle TestOrderTrackingPostgresDedupeUnderParallelRequests \
  TestOrderTrackingPostgresPeopleRepeatAndQuantityChange TestOrderTrackingPostgresHiddenAuthorCountsComments \
  TestOrderTrackingPostgresRowLevelSecurityIsolatesTenants TestOrderTrackingPostgresWindowTTLAndRetention \
  TestOrderTrackingPostgresClosersIdempotentAndLatestQuantityWins TestOrderTrackingPostgresClosersSanitizeAndNeverBlockCounting \
  TestOrderTrackingPostgresClosersHiddenAuthorAndRate TestOrderTrackingPostgresClosersRowLevelSecurityIsolatesTenants \
  TestOrderTrackingPostgresClosersRetentionPurgeAndDeletion; do
  grep -q "^--- PASS: $t " "$log"
done
# Pure parser golden table, ingest hook and HTTP contract are required too, never silently filtered out.
(cd cmd/ai-connector-service && go test -race -count=1 -v -run '^(TestOrderCommentParserGolden|TestOrderTextNormalization|TestOrderTracking.*)$' ./internal/usecase ./internal/delivery/http) | tee -a "$log"
for t in TestOrderCommentParserGolden TestOrderTextNormalization TestOrderTrackingHookRecordsAndTheCommentStillReachesQA \
  TestOrderTrackingStoreErrorIsRetryableButNeverBlocksQA TestOrderTrackingHiddenAuthorIsNotAPerson TestOrderTrackingCheapPrefilterAndOffSwitches \
  TestOrderTrackingViewCountModeAndPrivacy TestOrderTrackingSettingsValidation TestOrderTrackingHangOrPanicNeverBlocksQA TestOrderTrackingRoutesDisabledByDefault \
  TestOrderTrackingRolesAndTenantMembership TestOrderTrackingErrorMapping TestOrderTrackingClosersRolesAndDelete \
  TestOrderTrackingPassesCloserIdentityAndNeverFailsOnItsStore TestOrderTrackingClosersViewProfileLinkAndTruncation; do
  grep -q "^--- PASS: $t " "$log"
done
if grep -q -- '--- SKIP:' "$log"; then echo 'order tracking proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL order tracking - who-closed identity (idempotent, hidden, RLS, 90-day purge, 000118 down/up), source dedupe under parallel delivery, people/repeat/review, hidden authors as comments, RLS with a restricted non-owner role, TTL and retention purge, 000097 down/up'
