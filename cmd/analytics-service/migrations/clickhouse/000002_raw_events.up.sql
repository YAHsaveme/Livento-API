CREATE TABLE IF NOT EXISTS raw_events
(
    event_id String,
    event_type LowCardinality(String),
    event_version LowCardinality(String),
    tenant_id String,
    session_id String,
    request_id String,
    correlation_id String,
    source LowCardinality(String),
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingested_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64,
    payload String CODEC(ZSTD(3)),
    payload_hash FixedString(64),
    kafka_topic LowCardinality(String),
    kafka_partition Int32,
    kafka_offset Int64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, toDate(occurred_at), event_type, session_id, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{RAW_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
