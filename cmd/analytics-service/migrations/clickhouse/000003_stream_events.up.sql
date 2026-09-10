CREATE TABLE IF NOT EXISTS stream_events
(
    tenant_id String,
    session_id String,
    event_id String,
    event_type LowCardinality(String),
    status LowCardinality(String),
    ai_host_id String,
    ai_host_config_id String,
    platform LowCardinality(String),
    platform_account_id String,
    external_session_id String,
    actor_id String,
    reason LowCardinality(String),
    scheduled_start_at Nullable(DateTime64(3, 'UTC')),
    actual_start_at Nullable(DateTime64(3, 'UTC')),
    actual_end_at Nullable(DateTime64(3, 'UTC')),
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingested_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, toDate(occurred_at), session_id, event_type, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{FACT_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
