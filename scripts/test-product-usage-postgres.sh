#!/usr/bin/env bash
# Run against a disposable, fully migrated database. Never use production or 5432.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
: "${LIVENTO_PRODUCT_USAGE_TEST_DATABASE_URL:?Set a disposable migrated PostgreSQL DSN (local cluster: 127.0.0.1:55432)}"
log=$(mktemp)
trap 'rm -f "$log"' EXIT
export GOWORK=off
(cd "$root/cmd/analytics-service" && go test -count=1 -v -run '^TestProductUsage(ConsentPostgres|HTTPPostgres)$' . ./internal/repository) | tee "$log"
grep -q '^--- PASS: TestProductUsageConsentPostgres ' "$log"
grep -q '^--- PASS: TestProductUsageHTTPPostgres ' "$log"
if grep -q '^--- SKIP: TestProductUsageConsentPostgres ' "$log"; then exit 1; fi
