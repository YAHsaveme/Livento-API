# ADR 0008: ClickHouse analytics projection

> Được khôi phục từ ADR 0003 của bản gốc; đổi số thành 0008 để tránh trùng ADR AWS hiện hữu. Quyết định và ngày lịch sử được giữ nguyên.

- Status: Accepted
- Date: 2026-07-11
- Owners: Data Platform, Livestream Platform

## Context

LIVENTO needs near-real-time, tenant-isolated analytics for stream lifecycle, viewer engagement, AI execution, billing usage, and moderation. PostgreSQL remains the transactional source of truth and must not absorb high-volume analytical scans.

Kafka delivery is at least once. ClickHouse 24 merges `ReplacingMergeTree` rows asynchronously, while incremental materialized views process inserted blocks before replacement. Retried events can therefore over-count a pre-aggregated materialized view.

## Decision

1. `analytics-service` consumes the canonical Kafka envelope and stores an immutable raw event plus one typed fact where applicable.
2. All fact tables use `ReplacingMergeTree(ingestion_version)`, monthly partitions, and a tenant-first sorting key.
3. Query endpoints use `FINAL` so duplicates are removed before a background merge completes.
4. Raw payloads expire after 90 days by default. Typed facts expire after 730 days. Both values are deployment settings expanded into migrations.
5. Viewer identifiers are SHA-256 pseudonyms salted with tenant ID and `ANALYTICS_VIEWER_HASH_SALT`; viewer identifiers and engagement text are redacted from the raw payload before it is written to ClickHouse.
6. Consumer offsets are committed only after raw and typed facts are written. Invalid JSON is copied to `analytics.dead-letter` before its source offset is committed.
7. Incremental aggregate materialized views are deferred on ClickHouse 24. High-volume rollups will use idempotent scheduled rebuilds or a later ClickHouse feature set with verified dependent-view deduplication.

## Consequences

- Dashboard queries are correct under Kafka retries but pay the cost of `FINAL` until parts merge.
- Raw and typed inserts are not transactional. A partial write is repaired by replay because both tables are replacing and keyed by the stable event ID.
- Tenant/time filters are mandatory at the API boundary and align with sparse-index order.
- Multi-node production ClickHouse requires a follow-up ADR for replicated engines, coordination, backups, and distributed tables.

## Rejected alternatives

- PostgreSQL-only analytics: unsuitable for sustained event scans and retention volume.
- ClickHouse Kafka Engine as the first ingestion layer: reduces application control over validation, DLQ behavior, privacy transforms, and tenant-aware observability.
- Incremental aggregate materialized views on retried source events: can count duplicates even when the source table later replaces them.
