-- Durable terminal-notification intents. ROLLOUT WATERMARK: this migration's commit time.
-- Only a stream_sessions transition from a NON-terminal status into ended/failed/canceled that
-- happens after this migration creates an intent. Nothing is backfilled and a terminal->terminal
-- correction of a historical session never creates one, so no historical session is mailed.
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS public.terminal_notification_intents (
 tenant_id uuid NOT NULL REFERENCES public.tenants(id) ON DELETE CASCADE,
 session_id uuid NOT NULL REFERENCES public.stream_sessions(id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 processed_at timestamptz,
 attempts integer NOT NULL DEFAULT 0,
 next_attempt_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(tenant_id,session_id)
);
CREATE INDEX IF NOT EXISTS idx_terminal_notification_pending ON public.terminal_notification_intents(next_attempt_at,created_at,session_id) WHERE processed_at IS NULL;
ALTER TABLE public.terminal_notification_intents ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON public.terminal_notification_intents FROM PUBLIC;
CREATE OR REPLACE FUNCTION public.record_terminal_notification_intent() RETURNS trigger
 LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 INSERT INTO public.terminal_notification_intents(tenant_id,session_id)
 VALUES(NEW.tenant_id,NEW.id) ON CONFLICT(tenant_id,session_id) DO NOTHING;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION public.record_terminal_notification_intent() FROM PUBLIC;
DROP TRIGGER IF EXISTS trg_terminal_notification_intent ON public.stream_sessions;
CREATE TRIGGER trg_terminal_notification_intent AFTER UPDATE OF status ON public.stream_sessions
 FOR EACH ROW WHEN (NEW.status::text IN ('ended','failed','canceled') AND OLD.status::text NOT IN ('ended','failed','canceled'))
 EXECUTE FUNCTION public.record_terminal_notification_intent();
