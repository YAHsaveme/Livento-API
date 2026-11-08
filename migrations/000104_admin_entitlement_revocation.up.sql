-- Group 3B (1/2): entitlement revocation and clawback receipts, the clawback ledger kind and the audit routes of the new admin
-- endpoints. Additive: an older binary ignores everything here. The refund table and the views are migration 000105 (they only depend
-- on tables an A2 round trip can replay).
SET LOCAL lock_timeout = '5s';

-- 1. Revoked lots (a refunded purchase) never get spendable balance back, and a durable receipt per clawback request key makes
-- every replay (including a zero-result or missing-lot success) a no-op that returns the stored result.
ALTER TABLE live_credit_lots ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ;
ALTER TABLE credit_wallet_lots ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ;
CREATE TABLE IF NOT EXISTS clawback_receipts (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    wallet TEXT NOT NULL CHECK (wallet IN ('minutes', 'credit')),
    request_key TEXT NOT NULL CHECK (char_length(request_key) BETWEEN 1 AND 200),
    result JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, wallet, request_key)
);
CREATE OR REPLACE FUNCTION clawback_receipts_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'clawback receipts are append-only'; END; $$;
DROP TRIGGER IF EXISTS clawback_receipts_no_edit ON clawback_receipts;
CREATE TRIGGER clawback_receipts_no_edit BEFORE UPDATE OR DELETE ON clawback_receipts
    FOR EACH ROW EXECUTE FUNCTION clawback_receipts_append_only();
ALTER TABLE clawback_receipts ENABLE ROW LEVEL SECURITY;
ALTER TABLE clawback_receipts FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON clawback_receipts;
CREATE POLICY tenant_isolation ON clawback_receipts USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
DO $receipts$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.live_credit_lots'::regclass AND a.privilege_type = 'UPDATE' AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT ON public.clawback_receipts TO %s', r);
    END LOOP;
END $receipts$;

-- 2. Minute-wallet clawback entry: a session-less debit that never counts as usage. Both constraints are EXTENDED from their live
-- definitions, so every shape added by other migrations (session adjustments, the sessionless admin deduction of 000103) is kept.
DO $ledger$
DECLARE
    def text;
    kinds text[];
BEGIN
    SELECT pg_get_constraintdef(c.oid) INTO def FROM pg_constraint c
        WHERE c.conrelid = 'public.live_credit_ledger_entries'::regclass AND c.conname = 'live_credit_ledger_kind_check';
    SELECT array_agg(DISTINCT m[1]) INTO kinds FROM regexp_matches(def, '''([^'']+)''', 'g') AS m;
    kinds := ARRAY(SELECT DISTINCT unnest(kinds || ARRAY['clawback']));
    EXECUTE format('ALTER TABLE public.live_credit_ledger_entries DROP CONSTRAINT live_credit_ledger_kind_check, ADD CONSTRAINT live_credit_ledger_kind_check CHECK (entry_kind IN (%s))',
        (SELECT string_agg(quote_literal(k), ',' ORDER BY k) FROM unnest(kinds) k));

    SELECT pg_get_constraintdef(c.oid) INTO def FROM pg_constraint c
        WHERE c.conrelid = 'public.live_credit_ledger_entries'::regclass AND c.conname = 'live_credit_ledger_shape_check';
    IF def NOT LIKE '%clawback%' THEN
        EXECUTE format('ALTER TABLE public.live_credit_ledger_entries DROP CONSTRAINT live_credit_ledger_shape_check, ADD CONSTRAINT live_credit_ledger_shape_check CHECK (%s OR (entry_kind = ''clawback'' AND direction = ''debit'' AND business_session_id IS NULL AND runtime_session_id IS NULL AND generation IS NULL AND actor_id <> '''' AND reason_code <> ''''))',
            substr(def, 7));
    END IF;
END $ledger$;

-- 3. Audit routes of the new endpoints. The CHECK is rebuilt from its CURRENT definition so routes added by other
-- migrations (000102/000103) are kept. 'revenue-plans' joins the 366-day list like 'revenue'.
DO $routes$
DECLARE
    def text;
    routes text[];
    extra text[] := ARRAY['revenue-plans', 'costs-tenants', 'costs-rates', 'audit-rows', 'order-commands'];
BEGIN
    SELECT pg_get_constraintdef(c.oid) INTO def FROM pg_constraint c
        WHERE c.conrelid = 'public.platform_admin_audit'::regclass AND c.conname = 'platform_admin_audit_route_check';
    SELECT array_agg(DISTINCT m[1]) INTO routes FROM regexp_matches(def, '''([^'']+)''', 'g') AS m;
    routes := ARRAY(SELECT DISTINCT unnest(routes || extra));
    EXECUTE format('ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check, ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN (%s))',
        (SELECT string_agg(quote_literal(r), ',' ORDER BY r) FROM unnest(routes) r));

    SELECT pg_get_constraintdef(c.oid) INTO def FROM pg_constraint c
        WHERE c.conrelid = 'public.platform_admin_audit'::regclass AND c.conname = 'platform_admin_audit_check';
    IF def NOT LIKE '%revenue-plans%' THEN
        def := regexp_replace(def, '(''revenue-orders''(::[a-z ]+)?)', '\1, ''revenue-plans''');
        -- Replayed on top of an older window check (an A2 round trip unwinds 000078 first): anchor on 'revenue' instead.
        IF def NOT LIKE '%revenue-plans%' THEN
            def := regexp_replace(def, '(''revenue''(::[a-z ]+)?)', '\1, ''revenue-plans''');
        END IF;
        IF def NOT LIKE '%revenue-plans%' THEN RAISE EXCEPTION 'audit window check has an unexpected shape'; END IF;
        EXECUTE format('ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_check, ADD CONSTRAINT platform_admin_audit_check %s', def);
    END IF;
END $routes$;
