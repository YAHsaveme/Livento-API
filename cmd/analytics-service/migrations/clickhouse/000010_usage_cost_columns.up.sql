ALTER TABLE usage_events
    ADD COLUMN IF NOT EXISTS cost_micros Int64 DEFAULT 0 AFTER billable_quantity,
    ADD COLUMN IF NOT EXISTS currency LowCardinality(String) DEFAULT 'USD' AFTER cost_micros,
    ADD COLUMN IF NOT EXISTS provider LowCardinality(String) DEFAULT '' AFTER currency,
    ADD COLUMN IF NOT EXISTS model_id LowCardinality(String) DEFAULT '' AFTER provider
