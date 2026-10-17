#!/usr/bin/env bash
# Erase one tenant's rows from the ClickHouse analytics database (the analytics-service facts: raw/stream/engagement/ai/usage/
# moderation/viewer-count/web-traffic events). Complements scripts/ops/erase-tenant.sql, which covers PostgreSQL only.
#
# UNTESTED against a real ClickHouse (none is available where this was written): the first run must be a DRY RUN, read by a
# human, and the first real run supervised. Default is DRY RUN: it only prints the statements.
#
#   CLICKHOUSE_CLIENT='clickhouse-client --host H --user U --password-file F' \
#     bash scripts/ops/erase-tenant-clickhouse.sh <tenant uuid> <database> [--execute]
#
# Tables are discovered from system.columns (every base table with a tenant_id column), so a table added later is covered.
# ALTER ... DELETE is a mutation: it runs in the background and rewrites parts; check system.mutations until none is pending.
set -euo pipefail
tenant=${1:?tenant uuid}
db=${2:?database}
mode=${3:-}
client=${CLICKHOUSE_CLIENT:?set CLICKHOUSE_CLIENT to the clickhouse-client command line}
[[ "$tenant" =~ ^[0-9a-fA-F-]{36}$ ]] || { echo 'tenant must be a uuid' >&2; exit 2; }
[[ "$db" =~ ^[A-Za-z0-9_]+$ ]] || { echo 'database name must be [A-Za-z0-9_]+' >&2; exit 2; }

tables=$($client --query "SELECT c.table FROM system.columns c JOIN system.tables t ON t.database = c.database AND t.name = c.table
  WHERE c.database = '$db' AND c.name = 'tenant_id' AND t.engine NOT IN ('View','MaterializedView') ORDER BY c.table")
[ -n "$tables" ] || { echo "no tenant tables found in $db" >&2; exit 1; }
for t in $tables; do
  stmt="ALTER TABLE \`$db\`.\`$t\` DELETE WHERE tenant_id = '$tenant'"
  if [ "$mode" = "--execute" ]; then
    echo "RUN: $stmt"
    $client --query "$stmt"
  else
    echo "DRY RUN: $stmt"
  fi
done
if [ "$mode" = "--execute" ]; then
  echo "Mutations started. Check until empty: SELECT table, command FROM system.mutations WHERE database = '$db' AND NOT is_done"
else
  echo "Nothing executed. Re-run with --execute after reading the statements above."
fi
