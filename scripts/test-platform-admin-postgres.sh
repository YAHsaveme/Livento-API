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
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=livento_028_verify -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d livento_028_verify >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
# Round-trip proofs (A4, A2, sessions) downgrade schema only in this second
# fresh database, never in the shared HTTP database with its audit history.
docker exec "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 -c 'CREATE DATABASE livento_028_migration_verify' >/dev/null
docker exec "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 -c 'CREATE DATABASE livento_completion_verify' >/dev/null
docker exec "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 -c 'CREATE DATABASE livento_notifications_verify' >/dev/null
for database in livento_028_verify livento_028_migration_verify livento_completion_verify livento_notifications_verify; do
  for migration in migrations/*.up.sql; do
    docker exec -i "$container" psql -X -U postgres -d "$database" -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
  done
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
# Unwind the complete combined 000051..000075 sequence in reverse order.
# Keep the audit row and append-only guards; never drop a source before its views.
round_trip=()
for migration in migrations/*.up.sql; do
  version="${migration##*/}"
  if (( 10#${version%%_*} > 50 )); then round_trip+=("$migration"); fi
done
for ((i=${#round_trip[@]}-1; i>=0; i--)); do
  migration="${round_trip[i]%.up.sql}.down.sql"
  docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
done
for migration in "${round_trip[@]}"; do
  docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 --single-transaction < "$migration" >/dev/null
done
retained=$(docker exec "$container" psql -X -U postgres -d livento_028_verify -Atc 'SELECT count(*) FROM platform_admin_audit')
test "$retained" = 1
# Check the current finance views and restricted reader after the full replay.
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 < scripts/test-oc3-finance-reader.sql
export LIVENTO_028_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_TEST_MIGRATION_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_migration_verify?sslmode=disable"
export LIVENTO_028_TEST_READ_DATABASE_URL="postgres://platform_admin_test_reader:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_TEST_AUDIT_DATABASE_URL="postgres://platform_admin_test_auditor:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_028_TEST_SETTINGS_DATABASE_URL="postgres://platform_admin_test_settings:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_M4_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_M73_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_M73_TEST_OWNER_DATABASE_URL="postgres://m73_owner:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_AVATAR_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_verify?sslmode=disable"
export LIVENTO_AVATAR_TEST_MIGRATION_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_028_migration_verify?sslmode=disable"
export LIVENTO_028_GATEWAY_TEST=1
go test -race -count=1 -v ./cmd/platform-admin-service/... | tee "$log"
grep -q '^--- PASS: TestPlatformAdminPostgres ' "$log"
grep -q '^--- PASS: TestFinancePostgresReports ' "$log"
grep -q '^--- PASS: TestFinancePostgresAudit ' "$log"
grep -q '^--- PASS: TestPlatformAdminGateway ' "$log"
grep -q '^--- PASS: TestAuthoringSettingsPostgres ' "$log"
grep -q '^--- PASS: TestTheRestrictedLoginCanRunTheWorkflowAndNothingElse ' "$log"
grep -q '^--- PASS: TestTheDatabaseRefusesRejectionAfterAReconcile ' "$log"
grep -q '^--- PASS: TestARejectionBlockedOnTheRowLockIsRefusedWhenTheReconcileCommitsFirst ' "$log"
grep -q '^--- PASS: TestARawReconcileEventSetsTheFenceAndBlocksRejection ' "$log"
grep -q '^--- PASS: TestOnlyOneUnresolvedCommandExistsPerTenantEvenWhenCreatedConcurrently ' "$log"
for t in TestAvatarLifecycleIdempotencyAndConflicts TestAvatarRoleCannotDeleteTruncateOrTouchProtectedColumns TestAvatarImmutabilityTriggerAndTempTableShadowing TestAvatarGuardWaitsForAConcurrentReference TestOnlyOneOfTwoLastActiveAvatarsCanBeRetiredConcurrently TestAvatarAuditRouteCheckIsTheLastMigrationPlusTwoAndRoundTrips TestAvatarDownMigrationPreservesEvidenceAndReplays TestAvatarLastActiveTriggerRejectsRepeatableReadSnapshot TestAvatarWritesStayReadCommittedEvenWhenTheSessionDefaultIsNot TestAvatarRoleValidationRejectsExtraPrivileges; do
  grep -q "^--- PASS: $t " "$log"
done
# The support-case suite lives in customer-service and needs this isolated database; the M5 proof cannot run it.
(cd cmd/customer-service && go test -race -count=1 -v -run 'TestM4SupportPostgres|TestTask3ProfileRepositoryPostgres' ./internal/repository) | tee -a "$log"
for t in TestTask3ProfileRepositoryPostgresDefaultsCASReplayAudit TestM4SupportPostgresAtomicReplayConcurrencyConsent TestM4SupportPostgresDBGuardsAndLifecycle TestM4SupportPostgresOrdinaryOwnerWritesWithRLS; do
  grep -q "^--- PASS: $t " "$log"
done
# M7.3 cost ingest (after the suite above, whose round-trip test recreates the table): the real writer is the table owner (RLS is ENABLE, not FORCE), never a superuser.
docker exec -i "$container" psql -X -U postgres -d livento_028_verify -v ON_ERROR_STOP=1 >/dev/null <<SQL
CREATE ROLE m73_owner LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '$password';
-- Production's service role owns its tables (RLS is ENABLE, not FORCE), so it reads the session tables without a tenant GUC.
ALTER TABLE session_cost_events OWNER TO m73_owner;
ALTER TABLE stream_sessions OWNER TO m73_owner;
ALTER TABLE ai_runtime_sessions OWNER TO m73_owner;
SQL
# The cost-ingest suite lives in ai-connector-service and needs the same isolated database.
(cd cmd/ai-connector-service && go test -race -count=1 -v -run 'TestSessionCost' ./internal/repository) | tee -a "$log"
for t in TestSessionCostReplayDoesNotDoubleCountAndConflictIsAnError TestSessionCostConcurrentReplayStoresOneRow TestSessionCostWrongTenantOrIdentityIsRejected TestSessionCostTwoParallelSessionsSumSeparatelyAndByTenant TestSessionCostRowLevelSecurityIsolatesTenantScopedRoles TestSessionCostIsNotBillingOrLiveCredit; do
  grep -q "^--- PASS: $t " "$log"
done
grep -q '^--- PASS: TestSessionCostsPostgres ' "$log"
if grep -q -- '--- SKIP:' "$log"; then echo '028 proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL two-tenant aggregates, restricted roles, audit, flag-off and both runtime gateways; migration down/up preserves audit'

# Completion security and customer flows use a third disposable DB, isolated from migration round-trips.
export LIVENTO_COMPLETION_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_completion_verify?sslmode=disable"
go test -race -count=1 -v ./cmd/auth-service/... ./cmd/customer-service/... ./pkg/middleware ./pkg/config | tee "$log"
for required in TestGoogleBrowserCallbackRedirectsWithoutCredentials TestGoogleCallbackFailuresRedirectGenericallyAndConfiguredOrigin TestOAuthReturnPathRejectsExternalAndAmbiguousDestinations TestTerminalIntentRepairsMissingKafkaWithoutHistoricalBackfill TestCompletionIssuerRequiresConsentAndVerificationClaims TestCompletionVerificationAttemptsExpiryAndReplay TestCompletionVerificationConcurrentOnceAndPrivateExport TestCompletionLoginBackoffSharedAcrossIPAndEmailCase TestCompletionTerminalEmailReplayRetentionAndBillingIsolation TestRequiredAccountVerificationRejectsLegacyUnverifiedAndWrongTerms; do
 grep -q "^--- PASS: $required " "$log" || { echo "Required completion proof absent: $required" >&2; exit 1; }
done

# Inbox has its own database so earlier migration round-trips cannot drop its producer.
export LIVENTO_INBOX_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_notifications_verify?sslmode=disable"
(cd cmd/customer-service && go test -race -count=1 -v -run 'TestOperationalInbox|TestCustomerContact|TestCustomerFeedback' ./internal/repository) | tee "$log"
for required in TestCustomerFeedbackPostgresRetryRateAndMembership TestCustomerContactPostgresPrivateConsentAndVerification TestCustomerContactFeedbackHTTPPostgres TestOperationalInboxRestoresWarningAfterRoleRestored TestOperationalInboxAtomicPrivatePagingAndRead TestOperationalInboxExpiryDedupeResolveAndNoSecrets TestOperationalInboxRecipientRLSSupportsRestrictedRole TestOperationalInboxHTTPFeatureGateAndIsolation; do
 grep -q "^--- PASS: $required " "$log" || { echo "Required inbox proof absent: $required" >&2; exit 1; }
done
if grep -q -- '--- SKIP:' "$log"; then echo 'Inbox proof must not skip tests' >&2; exit 1; fi

# Studio consent uses its own table and a dedicated restricted-role proof.
export LIVENTO_PRODUCT_USAGE_TEST_DATABASE_URL="$LIVENTO_COMPLETION_TEST_DATABASE_URL"
bash scripts/test-product-usage-postgres.sh
