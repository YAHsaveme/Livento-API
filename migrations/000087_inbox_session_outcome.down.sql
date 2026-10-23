SET LOCAL lock_timeout = '5s';
-- Refuse to discard customer outcome evidence. Roll forward after any receipt exists.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM notification_inbox WHERE outcome <> '') THEN
  RAISE EXCEPTION 'refusing to discard notification outcome evidence';
 END IF;
END $$;
CREATE OR REPLACE FUNCTION record_operational_inbox_intent() RETURNS trigger
 LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE resource uuid;
BEGIN
 IF NEW.tenant_id IS NULL OR NEW.recipient_user_id IS NULL OR
    NEW.template NOT IN ('payment_received','credit_granted','balance_low','credit_exhausted','session_ended') THEN RETURN NEW; END IF;
 IF NOT EXISTS(SELECT 1 FROM public.tenant_members m JOIN public.users u ON u.id=m.user_id
   WHERE m.tenant_id=NEW.tenant_id AND m.user_id=NEW.recipient_user_id AND u.is_active) THEN RETURN NEW; END IF;
 IF NEW.template='session_ended' AND split_part(NEW.dedupe_key,':',2) ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
  resource:=split_part(NEW.dedupe_key,':',2)::uuid;
 END IF;
 INSERT INTO public.notification_inbox(tenant_id,recipient_user_id,kind,source_key,resource_id)
 VALUES(NEW.tenant_id,NEW.recipient_user_id,NEW.template,encode(sha256(convert_to(NEW.dedupe_key,'UTF8')),'hex'),resource)
 ON CONFLICT(tenant_id,recipient_user_id,source_key) DO NOTHING;
 RETURN NEW;
END $$;
ALTER TABLE notification_inbox DROP COLUMN outcome;
