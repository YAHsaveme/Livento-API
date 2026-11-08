-- Credit wallet fences. A refund of a consumption key that does not exist (yet) records a FENCE for that key in the same
-- transaction; a later consume with the same key is then rejected (409 CREDIT_CONSUMPTION_FENCED). It closes the gap where a
-- worker paused before its consume could still charge after a sweeper had already closed its attempt with a "not found"
-- refund. Additive, small, re-runnable. The wallet takes a per-tenant advisory lock around every operation, which is also
-- what orders a fence against a consume.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS credit_wallet_fences (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    consume_key TEXT NOT NULL CHECK (char_length(consume_key) BETWEEN 1 AND 200),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, consume_key)
);

ALTER TABLE credit_wallet_fences ENABLE ROW LEVEL SECURITY;
ALTER TABLE credit_wallet_fences FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON credit_wallet_fences;
CREATE POLICY tenant_isolation ON credit_wallet_fences USING (tenant_id = current_setting('app.current_tenant', true)::uuid);

-- Same privilege mirroring as 000100: every role that can UPDATE live_credit_lots (other than its owner) gets the wallet
-- access; without such a role (owner-shaped deployment) nothing is granted.
DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.live_credit_lots'::regclass AND a.privilege_type = 'UPDATE'
          AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT ON credit_wallet_fences TO %s', r);
    END LOOP;
END $grants$;
