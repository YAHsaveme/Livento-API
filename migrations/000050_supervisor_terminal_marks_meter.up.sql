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
