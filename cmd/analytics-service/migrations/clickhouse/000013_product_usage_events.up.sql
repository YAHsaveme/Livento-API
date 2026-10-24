CREATE TABLE IF NOT EXISTS product_usage_events (
 tenant_id UUID,
 event_id UUID,
 event_type LowCardinality(String),
 user_id_hash FixedString(64),
 session_id_hash FixedString(64),
 route_key LowCardinality(String),
 feature_key LowCardinality(String),
 device_class LowCardinality(String),
 occurred_at DateTime64(3, 'UTC'),
 received_at DateTime64(3, 'UTC'),
 expires_at DateTime('UTC')
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(occurred_at)
ORDER BY (tenant_id, user_id_hash, event_id)
TTL expires_at DELETE;
