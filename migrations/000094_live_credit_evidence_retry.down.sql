-- Restore the 000049 body of live_credit_pending_evidence_v1 (CREATE OR REPLACE keeps its owner and the
-- EXECUTE grants), then drop the retry schedule. No evidence is lost: retry rows only delay a row.
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION live_credit_pending_evidence_v1(p_limit integer)
RETURNS TABLE (webhook_event_id uuid, tenant_id uuid, event_id text, received_at timestamptz, raw_payload jsonb)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
    SELECT w.id, w.tenant_id, w.event_id::text, w.received_at, w.raw_payload
      FROM public.webhook_events w
     WHERE w.source = 'ai_runtime'
       AND w.event_type = 'ai.execution.usage_evidence'
       AND w.signature_valid
       AND NOT EXISTS (SELECT 1 FROM public.live_credit_evidence_intake i WHERE i.webhook_event_id = w.id)
     ORDER BY w.received_at, w.id
     LIMIT LEAST(GREATEST(COALESCE(p_limit, 100), 1), 500)
$fn$;

DROP FUNCTION IF EXISTS live_credit_defer_evidence_v1(uuid);
DROP TABLE IF EXISTS live_credit_evidence_retry;
