SET LOCAL lock_timeout = '5s';

DROP TRIGGER IF EXISTS trg_ai_runtime_terminal_mark_meter ON ai_runtime_terminal_outcomes;
DROP FUNCTION IF EXISTS live_credit_mark_meter_for_terminal_v1();

CREATE OR REPLACE FUNCTION p0_media_health_intervals_close_only() RETURNS trigger AS $$
BEGIN
    IF OLD.ended_at IS NOT NULL
       OR NEW.ended_at IS NULL
       OR NEW.id IS DISTINCT FROM OLD.id
       OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
       OR NEW.stream_session_id IS DISTINCT FROM OLD.stream_session_id
       OR NEW.generation IS DISTINCT FROM OLD.generation
       OR NEW.source IS DISTINCT FROM OLD.source
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.started_at IS DISTINCT FROM OLD.started_at THEN
        RAISE EXCEPTION 'p0_media_health_intervals may only be closed once';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

ALTER TABLE p0_media_health_intervals DROP COLUMN IF EXISTS last_observed_at;
