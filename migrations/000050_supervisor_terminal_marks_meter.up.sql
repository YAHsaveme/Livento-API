-- P0-FB-020: supervisor support. Idempotent and re-runnable (CREATE OR REPLACE, DROP ... IF EXISTS,
-- ADD COLUMN IF NOT EXISTS). Everything here is inert until the supervisor writes api_supervisor
-- terminal records or the media monitor records provider observation times (both behind
-- LIVENTO_FAILURE_SUPERVISOR_ENABLED): the trigger only fires for source = 'api_supervisor' and the
-- new column stays NULL otherwise.

-- Never queue behind a long transaction while taking the table locks below: fail fast and retry the
-- migration instead of blocking the writers of the live tables. Applies to this migration transaction only.
SET LOCAL lock_timeout = '5s';

-- 1. A lost-Runtime decision can arrive after the Live Credit meter already settled and finalized (for
-- example at lease expiry, before the supervisor's grace ran out). Recording that terminal makes the meter
-- dirty in the SAME transaction, so the settlement worker (which already selects dirty meters) re-settles
-- it and appends an adjustment credit for any over-charged tail. The function runs as its owner (the
-- migration role) because the inserting role has no UPDATE on the meter table. It changes only needs_settle.
CREATE OR REPLACE FUNCTION live_credit_mark_meter_for_terminal_v1() RETURNS trigger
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

DROP TRIGGER IF EXISTS trg_ai_runtime_terminal_mark_meter ON ai_runtime_terminal_outcomes;
CREATE TRIGGER trg_ai_runtime_terminal_mark_meter
AFTER INSERT ON ai_runtime_terminal_outcomes
FOR EACH ROW EXECUTE FUNCTION live_credit_mark_meter_for_terminal_v1();

-- 2. Provider observation time on open media intervals: every definitive provider observation of an OPEN
-- interval records its own time, so the supervisor can tell two distinct readings from one stored fact read
-- twice. The close-once guard keeps every other column immutable; while the interval is open only
-- last_observed_at may move, and only forward.
ALTER TABLE p0_media_health_intervals ADD COLUMN IF NOT EXISTS last_observed_at TIMESTAMPTZ;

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
