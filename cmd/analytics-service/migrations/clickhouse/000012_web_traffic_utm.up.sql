ALTER TABLE web_traffic_events
    ADD COLUMN IF NOT EXISTS utm_source LowCardinality(String) DEFAULT '',
    ADD COLUMN IF NOT EXISTS utm_medium LowCardinality(String) DEFAULT '',
    ADD COLUMN IF NOT EXISTS utm_campaign String DEFAULT '' CODEC(ZSTD(1))
