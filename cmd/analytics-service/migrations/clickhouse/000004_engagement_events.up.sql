CREATE TABLE IF NOT EXISTS engagement_events
(
    tenant_id String,
    session_id String,
    event_id String,
    engagement_type LowCardinality(String),
    platform LowCardinality(String),
    source LowCardinality(String),
    message_id String,
    platform_message_id String,
    viewer_id_hash FixedString(64),
    language LowCardinality(String),
    product_ids Array(String),
    like_count UInt64,
    share_count UInt64,
    follow_count UInt64,
    gift_value Int64,
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingested_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, toDate(occurred_at), platform, session_id, engagement_type, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{FACT_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
