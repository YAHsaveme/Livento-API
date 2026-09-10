CREATE TABLE IF NOT EXISTS usage_events
(
    tenant_id String,
    session_id String,
    event_id String,
    ledger_entry_id String,
    source_event_id String,
    usage_type LowCardinality(String),
    unit LowCardinality(String),
    quantity Float64,
    billable_quantity Float64,
    ai_job_id String,
    ai_session_id String,
    occurred_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingested_at DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    ingestion_version UInt64
)
ENGINE = ReplacingMergeTree(ingestion_version)
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, toDate(occurred_at), usage_type, session_id, event_id)
TTL toDateTime(occurred_at) + INTERVAL {{FACT_RETENTION_DAYS}} DAY DELETE
SETTINGS index_granularity = 8192
