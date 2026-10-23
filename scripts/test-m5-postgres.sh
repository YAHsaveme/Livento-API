#!/usr/bin/env bash
# Disposable M5 proof on real PostgreSQL: the system email outbox (customer-service). Proves the queue
# claims safely under two workers, recovers a dead worker's lease, refuses a stale worker, honours a
# cancellation, keeps retention honest and never leaves an email behind a rolled back settlement.
# Never touches existing databases or containers. Requires Docker, Go 1.26.7 and openssl.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
container="livento-m5-verify-$(openssl rand -hex 6)"
password=$(openssl rand -hex 24)
image="${LIVENTO_M5_POSTGRES_IMAGE:-postgres:16@sha256:1a6ab3f5345eb6dbe04a1349529caabdb0ab09293a09590fad07b2246bfa4b54}"
log=$(mktemp)
cleanup() { docker rm -fv "$container" >/dev/null 2>&1 || true; rm -f "$log"; }
trap cleanup EXIT
docker run -d --name "$container" -e POSTGRES_PASSWORD="$password" -e POSTGRES_DB=livento_m5_verify -p 127.0.0.1::5432 "$image" >/dev/null
ready=false
for _ in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d livento_m5_verify >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [ "$ready" != true ]; then echo 'isolated PostgreSQL startup failed' >&2; exit 1; fi
port=$(docker port "$container" 5432/tcp | awk -F: '{print $NF}')
psqlq() { docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 --single-transaction "$@" >/dev/null; }
for migration in migrations/*.up.sql; do
  psqlq -d livento_m5_verify < "$migration"
done
# 000059 must survive a down/up cycle (development rollback path) and stay additive.
# 000075 (platform admin) puts a view and a policy on email_outbox, so it is rolled back first and re-applied last.
psqlq -d livento_m5_verify < migrations/000075_platform_admin_latest_operations.down.sql
psqlq -d livento_m5_verify < migrations/000059_email_outbox.down.sql
psqlq -d livento_m5_verify < migrations/000059_email_outbox.up.sql
psqlq -d livento_m5_verify < migrations/000075_platform_admin_latest_operations.up.sql
# Restoring the email table drops its trigger: reapply the additive inbox producer.
psqlq -d livento_m5_verify < migrations/000085_operational_notification_inbox.up.sql
psqlq -d livento_m5_verify < migrations/000087_inbox_session_outcome.up.sql
export LIVENTO_M5_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_m5_verify?sslmode=disable"
# The settlement suite shares the database and must keep passing: the real queue writer now sits behind
# the same port it exercises.
export LIVENTO_M3_TEST_DATABASE_URL="$LIVENTO_M5_TEST_DATABASE_URL"
export LIVENTO_INBOX_TEST_DATABASE_URL="$LIVENTO_M5_TEST_DATABASE_URL"
# The whole repository package: the M5 queue suite (TestPostgres...) AND the M3 settlement suite, which now also proves
# that a top-up settles credit without touching the subscription.
(cd cmd/customer-service && go test -race -count=1 -v ./internal/repository) | tee "$log"
for t in TestCustomerFeedbackPostgresRetryRateAndMembership TestCustomerContactPostgresPrivateConsentAndVerification TestCustomerContactFeedbackHTTPPostgres TestPostgresEnqueueIsIdempotentPerDedupeKeyAndRecipient TestPostgresTwoWorkersNeverClaimTheSameMessage \
  TestPostgresExpiredLeaseIsReclaimedAndSentAgain TestPostgresStaleWorkerCannotResolveANewerClaim \
  TestPostgresCancellationDuringSendWinsAndIsNotResent TestPostgresRetentionDeletesEveryTerminalState \
  TestPostgresRecipientLookupIsPerTenantAndRole TestPostgresEnqueueRollsBackWithItsTransaction \
  TestPostgresMarkAttemptSchedulesRetryWithMatchingToken TestPostgresIsClaimValidDetectsCancellation TestPostgresQueuedEmailRechecksRecipient TestPostgresTenantMembershipRequiresActiveUser \
  TestPostgresDeletedRowIsNeitherValidForSendNorResurrected TestPostgresWorkerNeedsALoginThatIsNotSubjectToTheTenantPolicy \
  TestTopupSettlementGrantsCreditButNeverTouchesTheSubscription TestCatalogAndTopupListsAreSeparate TestATopupWithoutCreditIsRefusedByTheTable \
  TestSettlementHappensOncePerOrderWhateverTheEventKey TestSettlementExtendsOrRestartsTheSubscriptionByItsState; do
  grep -q "^--- PASS: $t " "$log"
done
# Terminal-session email and its Kafka repair run on the same database and must PASS, never SKIP.
# They insist on their own database name, so give them one with every migration applied.
docker exec -i "$container" psql -X -U postgres -v ON_ERROR_STOP=1 -c 'CREATE DATABASE livento_completion_verify' >/dev/null
for migration in migrations/*.up.sql; do
  psqlq -d livento_completion_verify < "$migration"
done
export LIVENTO_COMPLETION_TEST_DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/livento_completion_verify?sslmode=disable"
(cd cmd/customer-service && go test -race -count=1 -v -run '^(TestCompletionTerminalEmailReplayRetentionAndBillingIsolation|TestTerminalIntentRepairsMissingKafkaWithoutHistoricalBackfill)$' ./internal/notification) | tee -a "$log"
for t in TestCompletionTerminalEmailReplayRetentionAndBillingIsolation TestTerminalIntentRepairsMissingKafkaWithoutHistoricalBackfill; do
  grep -q "^--- PASS: $t " "$log"
done
# Pure outcome/golden/formatter tests are required too, never silently filtered out.
(cd cmd/customer-service && go test -race -count=1 -v -run '^(TestSessionOutcomeClassificationAndPublicReasons|TestSessionOutcomeGolden|TestFormatCreditEdges)$' ./internal/notification) | tee -a "$log"
for t in TestSessionOutcomeClassificationAndPublicReasons TestSessionOutcomeGolden TestFormatCreditEdges; do
  grep -q "^--- PASS: $t " "$log"
done
# The same database proves live/connector request membership revocation.
(cd pkg && go test -race -count=1 -v -run '^TestPostgresWorkspaceRevocation$' ./middleware) | tee -a "$log"
grep -q '^--- PASS: TestPostgresWorkspaceRevocation ' "$log"
# Inbox is also exercised with the restored email producer, never exempted from no-SKIP.
for t in TestOperationalInboxRestoresWarningAfterRoleRestored TestOperationalInboxAtomicPrivatePagingAndRead TestOperationalInboxExpiryDedupeResolveAndNoSecrets TestOperationalInboxRecipientRLSSupportsRestrictedRole TestOperationalInboxHTTPFeatureGateAndIsolation; do
  grep -q "^--- PASS: $t " "$log"
done
# M5 part 2a: usage-service queues low / exhausted credit notices inside settlement (savepoint, once per day).
(cd cmd/usage-service && go test -race -count=1 -v -run 'TestPostgresBalanceNotice|TestPostgresGoLiveCheck' ./internal/repository) | tee -a "$log"
for t in TestPostgresBalanceNoticeLowThenExhaustedOncePerDay TestPostgresBalanceNoticeNeverPoisonsTheSettlementTransaction \
  TestPostgresBalanceNoticeSkipsInactiveOwner TestPostgresBalanceNoticeSkipsAnOwnerAddressThatCannotBeQueued \
  TestPostgresGoLiveCheckMatchesTheLeaseAvailability; do
  grep -q "^--- PASS: $t " "$log"
done
# TestM4SupportPostgres* and TestTask3ProfileRepositoryPostgres* need the 028 database and is proven by test-platform-admin-postgres.sh.
if grep -- '--- SKIP:' "$log" | grep -qvE 'TestM4SupportPostgres|TestTask3ProfileRepositoryPostgres'; then echo 'M5 proof must not skip tests' >&2; exit 1; fi
echo 'PASS: real PostgreSQL email outbox - idempotent enqueue, SKIP LOCKED claim, lease recovery, stale-worker fence, cancellation, retention, tenant-scoped recipients, transactional write'
