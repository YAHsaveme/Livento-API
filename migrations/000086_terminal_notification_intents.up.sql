-- New transitions only: never backfill historical terminal sessions or send old mail.
CREATE TABLE IF NOT EXISTS public.terminal_notification_intents (
 tenant_id uuid NOT NULL REFERENCES public.tenants(id) ON DELETE CASCADE,
 session_id uuid NOT NULL REFERENCES public.stream_sessions(id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 processed_at timestamptz,
 PRIMARY KEY(tenant_id,session_id)
);
CREATE INDEX IF NOT EXISTS idx_terminal_notification_pending ON public.terminal_notification_intents(created_at,session_id) WHERE processed_at IS NULL;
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
 FOR EACH ROW WHEN (NEW.status::text IN ('ended','failed','canceled') AND OLD.status IS DISTINCT FROM NEW.status)
 EXECUTE FUNCTION public.record_terminal_notification_intent();
