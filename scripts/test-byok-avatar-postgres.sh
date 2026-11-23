#!/usr/bin/env bash
# Disposable proof of the BYOK avatar feature (migrations 000098 + 000099 wave-2 providers/avatar_params, ai-connector-service) on real PostgreSQL: RLS tenant
# isolation with a NOSUPERUSER NOBYPASSRLS non-owner app role, max 5 live connections (also under parallel inserts),
# soft delete wipes the ciphertext, an avatar can reference only a connection of its own tenant and provider, the
# platform catalog is unchanged, the audit trail carries no secret, tenant erasure removes connections and private
# avatars, and 000098/000099 down/up round trips. Never touches existing databases or containers.
# Requires Docker, Go 1.26.7+ and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-byok-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_BYOK_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
db=livento_byok_verify
# -race is the gate default; set LIVENTO_GO_RACE=off where cgo is unavailable (e.g. a local Windows run).
race=-race
if [ "${LIVENTO_GO_RACE:-}" = off ]; then race=; fi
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
port=$(docker port "$container" 5432/tcp | head -n1 | awk -F: '{print $NF}' | tr -d '\r')
psqlq() { docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 --single-transaction "$@" >/dev/null; }
for migration in migrations/*.up.sql; do
  psqlq -d "$db" < "$migration"
done
# 000099 (wave 2) rolls back first, then 000098; both must survive a down/up cycle (development rollback path); up is re-runnable.
psqlq -d "$db" < migrations/000099_byok_avatar_wave2_providers.down.sql
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT count(*) FROM information_schema.columns WHERE table_name = 'avatar_catalog' AND column_name = 'avatar_params'")" = 0
psqlq -d "$db" < migrations/000099_byok_avatar_wave2_providers.up.sql
psqlq -d "$db" < migrations/000099_byok_avatar_wave2_providers.down.sql
psqlq -d "$db" < migrations/000098_byok_avatar_connections.down.sql
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT to_regclass('public.tenant_avatar_connections') IS NULL")" = t
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT count(*) FROM information_schema.columns WHERE table_name = 'avatar_catalog' AND column_name IN ('provider', 'connection_id')")" = 0
psqlq -d "$db" < migrations/000098_byok_avatar_connections.up.sql
psqlq -d "$db" < migrations/000098_byok_avatar_connections.up.sql
psqlq -d "$db" < migrations/000099_byok_avatar_wave2_providers.up.sql
psqlq -d "$db" < migrations/000099_byok_avatar_wave2_providers.up.sql
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT count(*) FROM information_schema.columns WHERE table_name = 'avatar_catalog' AND column_name IN ('provider', 'connection_id', 'avatar_params')")" = 3
# The two seeded platform avatars are untouched by the migration.
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT count(*) FROM avatar_catalog WHERE owner_tenant_id IS NULL AND connection_id IS NULL AND provider = 'lemonslice' AND avatar_params = '{}'::jsonb AND slug IN ('nhat-anh', 'nu-mac-dinh')")" = 2
# The application login is neither superuser, BYPASSRLS nor owner of the connection table: every statement must pass RLS.
# (In production the service role owns avatar_catalog, which has no tenant policy; the suite runs those statements as the owner.)
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE ROLE byok_app LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$password';
GRANT USAGE ON SCHEMA public TO byok_app;
GRANT SELECT, INSERT, UPDATE ON tenant_avatar_connections TO byok_app;
GRANT SELECT, UPDATE ON avatar_catalog TO byok_app;
GRANT INSERT ON tenant_audit_events TO byok_app;
GRANT SELECT ON customer_subscriptions, service_plans, payment_orders, live_credit_lots TO byok_app;
-- Product intake (approved claims from the merchant's ticked facts): lock the product row, check the freeze, read and write claims.
GRANT SELECT, UPDATE ON product_catalog_items TO byok_app;
GRANT SELECT ON product_variants TO byok_app;
GRANT SELECT, INSERT ON product_claims TO byok_app;
GRANT SELECT ON stream_session_products, ai_runtime_sessions TO byok_app;
SQL
# Nothing is open to PUBLIC.
test "$(docker exec "$container" psql -X -U postgres -d "$db" -Atc "SELECT has_table_privilege('public', 'tenant_avatar_connections', 'SELECT')")" = f
export LIVENTO_BYOK_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/$db?sslmode=disable"
export LIVENTO_BYOK_TEST_APP_DATABASE_URL="postgres://byok_app:$password@127.0.0.1:$port/$db?sslmode=disable"
(cd cmd/ai-connector-service && go test $race -count=1 -v -run '^TestBYOKPostgres' ./internal/repository) | tee "$log"
for t in TestBYOKPostgresRowLevelSecurityIsolatesTenants TestBYOKPostgresMaxFiveLiveConnections \
  TestBYOKPostgresSoftDeleteWipesCiphertext TestBYOKPostgresAvatarReferencesOnlySameTenantSameProvider \
  TestBYOKPostgresDeleteHidesAvatarsAndInUseGuard TestBYOKPostgresPlatformCatalogUnaffected TestBYOKPostgresAuditTrailHasNoSecret \
  TestBYOKPostgresRelinkDoesNotUnhideAnAdminHiddenAvatar TestBYOKPostgresDeleteConnectionRacingAvatarCreate \
  TestBYOKPostgresWave2ProvidersKindsAndParamsRoundTrip TestBYOKPostgresWave2ParamsShapeCheckAndFrozenWhenInUse \
  TestBYOKPostgresWave2PlatformCatalogAndLegacyKindsUnchanged TestBYOKPostgresPaidPlanDefinition \
  TestBYOKPostgresProductIntakeCommitRowShapeAndAudit TestBYOKPostgresProductIntakeIsolatesTenants \
  TestBYOKPostgresProductIntakeSkipsDuplicatesAndEnforcesTheCap TestBYOKPostgresProductIntakeFrozenProductIsRefused \
  TestBYOKPostgresProductIntakeConcurrentCommitsRespectTheCap TestBYOKPostgresProductIntakeConcurrentIdenticalFactsMakeOneRow \
  TestBYOKPostgresProductIntakeBusyMapsLockAndStatementTimeouts; do
  grep -q "^--- PASS: $t " "$log"
done
# Pure suites (crypto + Go/Python interop vector, service, session start, HTTP handlers, startup refusal) are required too.
(cd cmd/ai-connector-service && go test $race -count=1 -v -run '^(TestInteropVectorMatchesPythonOutput|TestVaultRoundTripAADAndRotation|TestTransitRoundTripAndRejections|TestBYOK.*|TestSessionStart.*|TestHTTPClient.*|TestCatalogRuntimeStart.*|TestParseBYOKProviders.*|TestBuildBYOKAvatarRefusesToStartWithoutKeys|TestProductIntake.*|TestExtract.*|TestCommit.*|TestIntakeLimiter.*|TestBuildProductIntake.*|TestPlanIntakeCommit.*|TestIntakeKey.*|TestRiskFlags.*|TestSoftFlags.*|TestCleanClaimText.*|TestIntakeExtract.*)$' . ./internal/avatarcred ./internal/usecase ./internal/delivery/http ./internal/domain) | tee -a "$log"
for t in TestInteropVectorMatchesPythonOutput TestVaultRoundTripAADAndRotation TestTransitRoundTripAndRejections \
  TestBYOKCreateEncryptsAndNeverReturnsTheKey TestBYOKCheckSealsTheKeyAndMapsCodes TestBYOKDeleteWipesAndSessionStartRefusesTheConnection \
  TestSessionStartSendsTheEnvelopeNotThePlaintextKey TestSessionStartRefusesGoneConnectionBeforeAnyProviderCall \
  TestHTTPClientSendsOnlyTheEnvelopeAndScrubsRuntimeErrors TestBYOKRoutesDisabledByDefault TestBYOKRolesAndTenantMembership \
  TestBYOKNoSecretInAnyResponseOrLog TestBYOKRateLimitAndLimitAndCheckErrors TestBuildBYOKAvatarRefusesToStartWithoutKeys \
  TestBYOKProviderListShapeWave2 TestBYOKWave2ProviderUnavailableUntilNamed TestBYOKAvatarParamsValidationTable \
  TestBYOKAvatarIDPatternsWave2 TestBYOKAvatarUpdateParamsValidatedAgainstOwnProvider TestCatalogRuntimeStartWave2KindsAndParams \
  TestHTTPClientWave2SendsParamsOutsideTheEnvelopeAndNeverTheKey TestSessionStartCarriesParamsForTenantAvatar \
  TestParseBYOKProvidersWave2NamesAreExplicit TestBYOKListShapeHasProviders \
  TestProductIntakeRoutesAreNotFoundWhenTheFlagIsOff TestProductIntakeEleventhExtractIs429WithRetryAfterHeaderAndJSONField \
  TestProductIntakeCommitRiskWithoutConfirmationListsTheIndexes TestExtractNeverLogsMerchantTextOrRuntimeBody \
  TestPlanIntakeCommitRefusesTheFortyFirstClaim TestBuildProductIntakeRefusesWithoutTheRuntimeInternalToken; do
  grep -q "^--- PASS: $t " "$log"
done
if grep -q -- '--- SKIP:' "$log"; then echo 'BYOK avatar proof must not skip tests' >&2; exit 1; fi
# Erasure: tenant A (connection with ciphertext + a private avatar pinned by its host configuration) goes, tenant B stays.
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 >/dev/null < scripts/ops/testdata/erasure-seed.sql
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 -v tenant=aaaaaaaa-0000-4000-8000-00000000000a -v operator=byok-test -v confirm=ERASE >/dev/null < scripts/ops/erase-tenant.sql
docker exec -i "$container" psql -X -U postgres -d "$db" -v ON_ERROR_STOP=1 >/dev/null < scripts/ops/testdata/erasure-assert.sql
echo 'PASS: real PostgreSQL BYOK avatar - RLS with a restricted non-owner role, max 5 connections under parallel inserts, soft delete wipes the key, same-tenant same-provider avatar references, platform catalog unchanged, audit without secrets, tenant erasure, 000098/000099 down/up (wave-2 providers + avatar_params)'
