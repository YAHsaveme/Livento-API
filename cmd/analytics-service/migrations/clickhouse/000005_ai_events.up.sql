CREATE TABLE IF NOT EXISTS ai_events
(
    tenant_id String,
    session_id String,
    event_id String,
    event_type LowCardinality(String),
    request_id String,
    ai_job_id String,
    ai_session_id String,
    model_id LowCardinality(String),
    status LowCardinality(String),
    error_code LowCardinality(String),
    latency_ms UInt64,
    input_tokens UInt64,
    output_tokens UInt64,
    gpu_seconds Float64,
    storage_bytes UInt64,
    artifact_count UInt32,
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingested_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, toDate(occurred_at), status, model_id, session_id, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{FACT_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
