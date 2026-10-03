-- P0-FB-020 / P1-2: a lost-Runtime decision by the API supervisor can arrive after the Live Credit
-- meter already settled and finalized (for example at lease expiry, before the supervisor's detection
-- grace ran out). Recording that terminal must make the meter dirty in the SAME transaction, so the
-- settlement worker (which already selects dirty meters) re-settles it and appends an adjustment
-- credit for the over-charged tail. The function runs as its owner (the migration role) because the
-- inserting role has no UPDATE on the meter table. It changes nothing but needs_settle.
CREATE FUNCTION live_credit_mark_meter_for_terminal_v1() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    IF NEW.source = 'api_supervisor' THEN
        UPDATE public.live_credit_session_meters
           SET needs_settle = true
         WHERE tenant_id = NEW.tenant_id
           AND business_session_id = NEW.stream_session_id::text
           AND runtime_session_id = NEW.runtime_session_id
           AND generation = NEW.generation;
    END IF;
    RETURN NEW;
END;
$fn$;

REVOKE ALL ON FUNCTION live_credit_mark_meter_for_terminal_v1() FROM PUBLIC;

CREATE TRIGGER trg_ai_runtime_terminal_mark_meter
AFTER INSERT ON ai_runtime_terminal_outcomes
FOR EACH ROW EXECUTE FUNCTION live_credit_mark_meter_for_terminal_v1();

-- P0-FB-020 / media freshness: every definitive provider observation of an OPEN interval records its
-- own observation time, so the API supervisor can tell two distinct readings from one cached answer
-- read twice. The close-once guard keeps every other column immutable; while the interval is open
-- only last_observed_at may move, and only forward.
ALTER TABLE p0_media_health_intervals ADD COLUMN last_observed_at TIMESTAMPTZ;

CREATE OR REPLACE FUNCTION p0_media_health_intervals_close_only() RETURNS trigger AS $$
BEGIN
    IF OLD.ended_at IS NOT NULL
       OR NEW.id IS DISTINCT FROM OLD.id
       OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
       OR NEW.stream_session_id IS DISTINCT FROM OLD.stream_session_id
       OR NEW.generation IS DISTINCT FROM OLD.generation
       OR NEW.source IS DISTINCT FROM OLD.source
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.started_at IS DISTINCT FROM OLD.started_at THEN
        RAISE EXCEPTION 'p0_media_health_intervals may only be closed once';
    END IF;
    IF NEW.ended_at IS NULL AND (NEW.last_observed_at IS NULL OR NEW.last_observed_at < COALESCE(OLD.last_observed_at, '-infinity'::timestamptz)) THEN
        RAISE EXCEPTION 'p0_media_health_intervals last_observed_at only moves forward';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
