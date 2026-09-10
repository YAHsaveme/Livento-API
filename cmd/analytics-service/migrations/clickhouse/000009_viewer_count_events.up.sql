CREATE TABLE IF NOT EXISTS viewer_count_events
(
    tenant_id String,
    session_id String,
    event_id String,
    platform LowCardinality(String),
    source LowCardinality(String),
    viewer_count UInt64,
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingested_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, toDate(occurred_at), platform, session_id, occurred_at, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{FACT_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
