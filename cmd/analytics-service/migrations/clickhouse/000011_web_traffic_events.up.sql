CREATE TABLE IF NOT EXISTS web_traffic_events
(
    tenant_id String,
    site_id LowCardinality(String),
    event_id UUID,
    event_type LowCardinality(String),
    visitor_id_hash FixedString(64),
    session_id UUID,
    path String CODEC(ZSTD(1)),
    target_key LowCardinality(String),
    referrer_host LowCardinality(String),
    device_class LowCardinality(String),
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    received_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, site_id, toDate(occurred_at), event_type, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{FACT_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
