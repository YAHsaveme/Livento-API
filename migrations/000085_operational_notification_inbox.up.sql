-- Operational inbox only. No provider, marketing opt-in or historical backfill.
CREATE TABLE IF NOT EXISTS notification_inbox (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 recipient_user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 kind text NOT NULL CHECK(kind IN ('payment_received','credit_granted','balance_low','credit_exhausted','session_ended','facebook_expiring','facebook_expired')),
 source_key text NOT NULL CHECK(length(source_key)=64),
 resource_id uuid,
 context_label text NOT NULL DEFAULT '' CHECK(length(context_label)<=200),
 source_expiry timestamptz,
 created_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 read_at timestamptz,
 resolved_at timestamptz,
 expires_at timestamptz NOT NULL DEFAULT (CURRENT_TIMESTAMP + interval '90 days'),
 UNIQUE(tenant_id,recipient_user_id,source_key)
);
CREATE INDEX IF NOT EXISTS idx_notification_inbox_recipient ON notification_inbox(tenant_id,recipient_user_id,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS idx_notification_inbox_unread ON notification_inbox(tenant_id,recipient_user_id) WHERE read_at IS NULL AND resolved_at IS NULL;
ALTER TABLE notification_inbox ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS notification_inbox_recipient ON notification_inbox;
CREATE POLICY notification_inbox_recipient ON notification_inbox
 USING(tenant_id=NULLIF(current_setting('app.current_tenant',true),'')::uuid AND recipient_user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid)
 WITH CHECK(tenant_id=NULLIF(current_setting('app.current_tenant',true),'')::uuid AND recipient_user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid);
REVOKE ALL ON notification_inbox FROM PUBLIC;

-- The email intent is already atomic with the business state. This records a minimal
-- in-app receipt in that same transaction, without copying email addresses or payloads.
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
REVOKE ALL ON FUNCTION record_operational_inbox_intent() FROM PUBLIC;
DROP TRIGGER IF EXISTS trg_email_operational_inbox ON email_outbox;
CREATE TRIGGER trg_email_operational_inbox AFTER INSERT ON email_outbox FOR EACH ROW EXECUTE FUNCTION record_operational_inbox_intent();
