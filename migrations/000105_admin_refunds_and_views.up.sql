-- Group 3B (2/2): the manual refund record per order, the operator events of the order trail, the refund-aware revenue view and the
-- row-level administrator access log view. Depends only on payment_orders, payment_order_events, service_plans, platform_admin_audit
-- and the 000051 roles, so the A2 round trip can unwind and replay it. Idempotent (CREATE ... IF NOT EXISTS / OR REPLACE).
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

-- 2. The money trail learns the operator steps.
ALTER TABLE payment_order_events DROP CONSTRAINT IF EXISTS payment_order_events_event_check;
ALTER TABLE payment_order_events ADD CONSTRAINT payment_order_events_event_check CHECK (event IN
    ('settled', 'credit_granted', 'credit_grant_parked', 'credit_grant_retry_requested', 'cancelled_by_operator', 'refund_requested', 'refunded'));

-- 3. Revenue view with the refund facts for the platform administrator reader. Same owner/ACL pattern as 000075.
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

    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;


-- 4. Row-level access log view.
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
    -- Whole audit rows (operator subject, route, outcome, normalized scope): never contact data, only opaque ids and enums.
    EXECUTE format('GRANT SELECT (id, subject_id, route, outcome, event_count, window_from, window_to, page_limit, page_offset, recorded_at) ON public.platform_admin_audit TO %I', owner_role);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);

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
