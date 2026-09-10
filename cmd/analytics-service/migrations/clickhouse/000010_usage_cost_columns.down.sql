ALTER TABLE usage_events
    DROP COLUMN IF EXISTS model_id,
    DROP COLUMN IF EXISTS provider,
    DROP COLUMN IF EXISTS currency,
    DROP COLUMN IF EXISTS cost_micros
