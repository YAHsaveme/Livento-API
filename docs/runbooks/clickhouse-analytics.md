# LIVENTO ClickHouse Analytics Runbook

## Scope

This runbook covers `analytics-service`, the `livento_analytics` ClickHouse database, Kafka consumer group `analytics-clickhouse-v1`, and dead-letter topic `analytics.dead-letter`.

## Data ownership

| Dataset | Purpose | Default retention |
|---|---|---:|
| `raw_events` | Audit, replay, schema evolution | 90 days |
| `stream_events` | Session lifecycle and platform state | 730 days |
| `engagement_events` | Viewer and commerce engagement | 730 days |
| `ai_events` | AI outcome, token, GPU and latency facts | 730 days |
| `usage_events` | Billable usage projection | 730 days |
| `moderation_events` | Policy flags and actions | 730 days |
| `stream_sessions_latest` | Latest session state view | Derived |

PostgreSQL is authoritative for products, users, tenants, streams, policies and billing ledgers. ClickHouse is a rebuildable analytics projection.

## Local startup

```powershell
docker compose up -d clickhouse kafka
cd cmd\analytics-service
$env:ANALYTICS_MIGRATE_ONLY='true'
go run .
```

For normal service mode, remove `ANALYTICS_MIGRATE_ONLY` and keep `ANALYTICS_CONSUMER_ENABLED=true`.

## Verification

```sql
SELECT version, name FROM schema_migrations FINAL ORDER BY version;
SELECT name, engine, partition_key, sorting_key
FROM system.tables
WHERE database = currentDatabase()
ORDER BY name;
SELECT event_type, count()
FROM raw_events FINAL
WHERE tenant_id = {tenant:String}
  AND occurred_at >= now() - INTERVAL 1 HOUR
GROUP BY event_type;
```

Readiness is available at `GET /readyz`. A `503` means ClickHouse cannot be pinged within two seconds.

## Operational signals

Monitor:

- Kafka consumer lag by group and topic.
- `analytics.dead-letter` arrival rate.
- HTTP error rate and P95/P99 query duration.
- `system.parts` active part count per table and partition.
- `system.query_log` rows read, memory usage and exceptions.
- Disk free space, merge queue, mutation queue and TTL deletion backlog.

Alert when consumer lag grows for 10 minutes, DLQ receives any sustained traffic, active parts exceed the operational baseline, disk free space falls below 20%, or `/readyz` fails for three consecutive checks.

## Replay

1. Fix the parser, schema, or upstream contract.
2. Deploy the corrected analytics-service with consumers disabled.
3. Confirm migrations and query compatibility.
4. Reset only the affected analytics consumer-group offsets to the chosen timestamp.
5. Enable consumers and watch lag, DLQ, insertion errors and duplicate-sensitive queries.
6. Compare ClickHouse usage totals with the PostgreSQL billing ledger before declaring replay complete.

Stable `event_id` plus `ReplacingMergeTree` makes replay idempotent at query time. Do not change event IDs during replay.

## DLQ recovery

Each DLQ record contains source topic, partition, offset, failure reason, original payload and failure time. Correct or discard the record through an audited operator workflow. Never republish an unvalidated payload directly to a production topic.

## Retention changes

Changing environment variables does not alter an already-created table TTL. Add a new checksum-protected migration using `ALTER TABLE ... MODIFY TTL`, test it on a copy, then deploy. Do not edit an applied migration.

## Backup and restore

Production must use ClickHouse-native backups or volume snapshots with restore drills. Preserve Kafka retention long enough to rebuild the analytical projection from source events. Validate restored row counts per tenant and day, then compare usage totals against PostgreSQL.

## Security

- Keep `CLICKHOUSE_DSN` and `ANALYTICS_VIEWER_HASH_SALT` in the secret manager.
- Rotate the viewer hash salt only with an approved identity-discontinuity plan.
- Expose ClickHouse native and HTTP ports only to approved workloads.
- Every public analytics request must pass JWT validation and `HasTenant` authorization.
