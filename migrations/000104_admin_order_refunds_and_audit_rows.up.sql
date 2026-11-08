-- Group 3B: manual refund record per order, refund-aware revenue view, row-level audit view, clawback ledger kind
-- and the audit routes of the new admin endpoints. Additive: an older binary ignores everything here.
SET LOCAL lock_timeout = '5s';

-- 1. One refund per order (the primary key is the idempotency fence). Money is returned OUTSIDE the system: this row only
-- records what the operator did (FULL refunds only: amount_vnd equals the order amount). 'pending' = recorded, entitlement clawback
-- not finished; 'refunded' = finished, and recovered < granted says which units were already spent or expired.
CREATE TABLE IF NOT EXISTS payment_order_refunds (
    order_id UUID PRIMARY KEY REFERENCES payment_orders(id) ON DELETE RESTRICT,
    tenant_id UUID NOT NULL,
    amount_vnd BIGINT NOT NULL CHECK (amount_vnd >= 1),
    reason TEXT NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 200),
    operator TEXT NOT NULL CHECK (char_length(operator) BETWEEN 1 AND 100),
    provider_reference TEXT CHECK (provider_reference IS NULL OR char_length(provider_reference) BETWEEN 1 AND 120),
    state TEXT NOT NULL CHECK (state IN ('pending', 'refunded')),
    minutes_granted_ms BIGINT NOT NULL CHECK (minutes_granted_ms >= 0),
    minutes_recovered_ms BIGINT CHECK (minutes_recovered_ms >= 0 AND minutes_recovered_ms <= minutes_granted_ms),
    credit_granted BIGINT NOT NULL CHECK (credit_granted >= 0),
    credit_recovered BIGINT CHECK (credit_recovered >= 0 AND credit_recovered <= credit_granted),
    requested_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMPTZ,
    CONSTRAINT payment_order_refunds_final_check CHECK (
        (state = 'pending' AND completed_at IS NULL AND minutes_recovered_ms IS NULL AND credit_recovered IS NULL)
        OR (state = 'refunded' AND completed_at IS NOT NULL AND minutes_recovered_ms IS NOT NULL AND credit_recovered IS NOT NULL))
);
CREATE OR REPLACE FUNCTION payment_order_refunds_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'payment order refunds are never deleted'; END IF;
    IF OLD.state <> 'pending' THEN RAISE EXCEPTION 'a finished refund is immutable'; END IF;
    IF NEW.order_id <> OLD.order_id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_vnd <> OLD.amount_vnd OR NEW.reason <> OLD.reason
       OR NEW.operator <> OLD.operator OR NEW.provider_reference IS DISTINCT FROM OLD.provider_reference
       OR NEW.minutes_granted_ms <> OLD.minutes_granted_ms OR NEW.credit_granted <> OLD.credit_granted OR NEW.requested_at <> OLD.requested_at THEN
        RAISE EXCEPTION 'only the clawback outcome of a pending refund can change';
    END IF;
    RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS payment_order_refunds_guard ON payment_order_refunds;
CREATE TRIGGER payment_order_refunds_guard BEFORE UPDATE OR DELETE ON payment_order_refunds
    FOR EACH ROW EXECUTE FUNCTION payment_order_refunds_guard();

-- 1b. The customer-service login may differ from the migration owner: give every non-owner role that can UPDATE payment_orders the
-- same access to the refund table (pattern of 000100).
DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.payment_orders'::regclass AND a.privilege_type = 'UPDATE' AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON public.payment_order_refunds TO %s', r);
    END LOOP;
END $grants$;

-- 1c. Revoked lots (a refunded purchase) never get spendable balance back, and a durable receipt per clawback request key makes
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

-- 2. The money trail learns the operator steps.
ALTER TABLE payment_order_events DROP CONSTRAINT IF EXISTS payment_order_events_event_check;
ALTER TABLE payment_order_events ADD CONSTRAINT payment_order_events_event_check CHECK (event IN
    ('settled', 'credit_granted', 'credit_grant_parked', 'credit_grant_retry_requested', 'cancelled_by_operator', 'refund_requested', 'refunded'));

-- 3. Minute-wallet clawback entry: a session-less debit that never counts as usage. Both constraints are EXTENDED from their live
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

-- 4. Views for the platform administrator reader. Same owner/ACL pattern as 000075.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
    acl_role text;
BEGIN
    IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role, reader_role)
        AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) <> 2 THEN
        RAISE EXCEPTION 'missing or unsafe platform admin roles';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT SELECT (order_id, amount_vnd, state) ON public.payment_order_refunds TO %I', owner_role);
    -- Whole audit rows (operator subject, route, outcome, normalized scope): never contact data, only opaque ids and enums.
    EXECUTE format('GRANT SELECT (id, subject_id, route, outcome, event_count, window_from, window_to, page_limit, page_offset, recorded_at) ON public.platform_admin_audit TO %I', owner_role);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);

    -- Existing columns keep their order; the refund facts are appended. A refund counts only once its clawback finished.
    CREATE OR REPLACE VIEW public.platform_admin_revenue_v1 (order_id, user_id, merchant_id, plan_id, plan_code, status, amount_vnd, currency, created_at, paid_at, provider, credit_grant_status, settled_at, paid_after_expiry, last_reconciled_at, product_kind, refund_amount_vnd, refund_state) WITH (security_barrier = true) AS
    SELECT o.id, o.user_id, o.tenant_id, o.plan_id, s.code, o.status, o.amount_vnd, o.currency, o.created_at, o.paid_at,
        o.provider, o.credit_grant_status, o.settled_at, o.paid_after_expiry, o.last_reconciled_at,
        o.product_kind, f.amount_vnd, f.state
    FROM public.payment_orders o JOIN public.service_plans s ON s.id=o.plan_id
    LEFT JOIN public.payment_order_refunds f ON f.order_id=o.id;
    COMMENT ON VIEW public.platform_admin_revenue_v1 IS
        'Transaction/order facts in all statuses, not a paid-revenue aggregate. Revenue requires paid status, non-null finite paid_at >= created_at, amount >= 1000 and VND currency; use the paid revenue aggregate views. Provider and settlement columns are safe operational facts. refund_* describe the manual refund record of the order (NULL when none); an order stays paid after a refund.';

    CREATE OR REPLACE VIEW public.platform_admin_audit_rows_v1 (id, subject_id, route, outcome, event_count, window_from, window_to, page_limit, page_offset, recorded_at) WITH (security_barrier = true) AS
    SELECT id, subject_id, route, outcome, event_count, window_from, window_to, page_limit, page_offset, recorded_at FROM public.platform_admin_audit;
    COMMENT ON VIEW public.platform_admin_audit_rows_v1 IS 'Row-level administrator access log: opaque subject id, route and outcome enums and normalized scope only.';

    EXECUTE 'REVOKE ALL ON public.platform_admin_audit_rows_v1 FROM PUBLIC';
    FOR acl_role IN
        SELECT DISTINCT r.rolname FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl JOIN pg_roles r ON r.oid = acl.grantee
        WHERE c.oid = to_regclass('public.platform_admin_audit_rows_v1') AND acl.grantee <> owner_role::regrole
    LOOP
        EXECUTE format('REVOKE ALL ON public.platform_admin_audit_rows_v1 FROM %I', acl_role);
    END LOOP;
    EXECUTE format('GRANT SELECT ON public.platform_admin_audit_rows_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;

-- 5. Audit routes of the new endpoints. The CHECK is rebuilt from its CURRENT definition so routes added by other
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
