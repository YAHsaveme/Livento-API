-- Live Credit intake: a retry schedule for evidence rows the worker cannot decide yet (runtime session
-- not bound, or a per-row failure). Before this, live_credit_pending_evidence_v1 returned the same oldest
-- undecided rows on every pass, so up to a whole batch of waiting rows could hold every later, decidable
-- row back for the reconciliation wait. A deferred row is hidden until its next_attempt_at and then comes
-- back exactly as before: the decision (accept, stale, invalid) and settlement are unchanged, and nothing
-- is lost because the anti-join on live_credit_evidence_intake still decides what is pending.
--
-- Only the two SECURITY DEFINER functions below read or write this table (owner = migration role), so it
-- needs no tenant RLS and the service role gets no table grant. Grant EXECUTE on
-- live_credit_defer_evidence_v1(uuid) to the usage role (docs/runbooks/live-credit-ledger.md). Without the
-- grant the worker logs the refused deferral and behaves as before the migration.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS live_credit_evidence_retry (
    webhook_event_id UUID PRIMARY KEY,
    attempts INTEGER NOT NULL DEFAULT 1,
    next_attempt_at TIMESTAMP WITH TIME ZONE NOT NULL,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);
REVOKE ALL ON live_credit_evidence_retry FROM PUBLIC;

-- Same contract as 000049, minus rows whose retry time has not come yet.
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
       AND NOT EXISTS (SELECT 1 FROM public.live_credit_evidence_retry r
                        WHERE r.webhook_event_id = w.id AND r.next_attempt_at > now())
     ORDER BY w.received_at, w.id
     LIMIT LEAST(GREATEST(COALESCE(p_limit, 100), 1), 500)
$fn$;

-- Hides one pending evidence row for 5 s, then 10, 20, 40 and at most 60 s per further attempt. Only a
-- row the pending function could return is recorded; anything else is a no-op, so a deferral racing an
-- intake that already committed writes nothing.
--
-- Each call first removes, bounded to 100 rows, retry records that no longer delay anything: the row was
-- decided (it has an intake row), or it was not deferred for a day (abandoned, or its webhook row is gone).
-- Removing a record never loses evidence: a still-pending row is simply returned again, backoff reset.
-- Cleanup runs only when something is deferred; what is left after deferrals stop is removed by the next one.
CREATE OR REPLACE FUNCTION live_credit_defer_evidence_v1(p_webhook_event_id uuid)
RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
    DELETE FROM public.live_credit_evidence_retry
     WHERE webhook_event_id IN (
           SELECT x.webhook_event_id
             FROM public.live_credit_evidence_retry x
            WHERE x.updated_at < now() - interval '1 day'
               OR EXISTS (SELECT 1 FROM public.live_credit_evidence_intake i WHERE i.webhook_event_id = x.webhook_event_id)
            LIMIT 100);

    INSERT INTO public.live_credit_evidence_retry AS r (webhook_event_id, attempts, next_attempt_at)
    SELECT w.id, 1, now() + interval '5 seconds'
      FROM public.webhook_events w
     WHERE w.id = p_webhook_event_id
       AND w.source = 'ai_runtime'
       AND w.event_type = 'ai.execution.usage_evidence'
       AND w.signature_valid
       AND NOT EXISTS (SELECT 1 FROM public.live_credit_evidence_intake i WHERE i.webhook_event_id = w.id)
    ON CONFLICT (webhook_event_id) DO UPDATE
       SET attempts = r.attempts + 1,
           next_attempt_at = now() + make_interval(secs => LEAST(60, 5 * power(2, LEAST(r.attempts, 4)))::double precision),
           updated_at = now()
$fn$;

REVOKE ALL ON FUNCTION live_credit_defer_evidence_v1(uuid) FROM PUBLIC;
