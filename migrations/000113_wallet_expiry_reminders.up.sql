-- Plan 4.4: reminder email 3 days before a wallet lot (live minutes, photo units, video units) expires.
-- One row = "this workspace was already reminded about this kind expiring at this instant", so a lot is reminded at most once
-- even though the job runs every few hours; reminded_on caps a workspace to one reminder email per day. Additive only.
-- The row is written in the SAME transaction as the email_outbox row (000059), so a reminder is never recorded without its
-- email and never emailed without being recorded. Holds no address and no payload (no personal data); not tenant-RLS'd because
-- the reminder job is a cross-tenant system worker, like email_outbox. Re-runnable.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS wallet_expiry_reminders (
    tenant_id   UUID        NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    kind        TEXT        NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL,
    reminded_on DATE        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, kind, expires_at),
    CONSTRAINT wallet_expiry_reminders_kind_check CHECK (kind IN ('live', 'photo', 'video'))
);
CREATE INDEX IF NOT EXISTS wallet_expiry_reminders_day ON wallet_expiry_reminders (tenant_id, reminded_on);
CREATE INDEX IF NOT EXISTS wallet_expiry_reminders_expires ON wallet_expiry_reminders (expires_at);

-- The app login is not the table owner in production: give it the access the reminder job needs (read, record, purge old rows),
-- to the same roles that hold UPDATE on payment_orders (same pattern as 000106 and 000114). Idempotent.
DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.payment_orders'::regclass AND a.privilege_type = 'UPDATE'
          AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT, DELETE ON wallet_expiry_reminders TO %s', r);
    END LOOP;
END $grants$;
