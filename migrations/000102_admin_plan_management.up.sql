-- Group 3A: platform administrator plan management. Additive: an append-only before/after history of every
-- service_plans change, three audit routes ('plans' read, 'plan-commands' create/update, 'tenant-wallets' read of both
-- wallets) and one restricted group role (same convention as the avatar role: an operator creates a LOGIN role that is its
-- only member and puts its URL in LIVENTO_PLATFORM_ADMIN_PLANS_DATABASE_URL). No existing row or reader changes.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS service_plan_history (
    id BIGSERIAL PRIMARY KEY,
    plan_code VARCHAR(50) NOT NULL,
    operator TEXT NOT NULL CHECK (char_length(operator) BETWEEN 1 AND 100),
    action TEXT NOT NULL CHECK (action IN ('create', 'update')),
    before JSONB,
    after JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT service_plan_history_before_check CHECK ((action = 'create') = (before IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_service_plan_history_code ON service_plan_history (plan_code, id DESC);

CREATE OR REPLACE FUNCTION service_plan_history_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'service plan history is append-only'; END; $$;
REVOKE ALL ON FUNCTION service_plan_history_append_only() FROM PUBLIC;
DROP TRIGGER IF EXISTS service_plan_history_no_edit ON service_plan_history;
CREATE TRIGGER service_plan_history_no_edit BEFORE UPDATE OR DELETE ON service_plan_history
    FOR EACH ROW EXECUTE FUNCTION service_plan_history_append_only();
DROP TRIGGER IF EXISTS service_plan_history_no_truncate ON service_plan_history;
CREATE TRIGGER service_plan_history_no_truncate BEFORE TRUNCATE ON service_plan_history
    FOR EACH STATEMENT EXECUTE FUNCTION service_plan_history_append_only();
REVOKE ALL ON TABLE service_plan_history FROM PUBLIC;
REVOKE ALL ON SEQUENCE service_plan_history_id_seq FROM PUBLIC;


-- Is any subscription or order bound to this plan? The plans role cannot read those tables (row security), so the answer comes
-- from a narrow SECURITY DEFINER function owned by the migrator: it returns one boolean, pins its search_path and only the plans
-- role may execute it.
CREATE OR REPLACE FUNCTION service_plan_in_use(p_code text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT EXISTS (SELECT 1 FROM public.payment_orders o JOIN public.service_plans p ON p.id = o.plan_id WHERE p.code = p_code)
        OR EXISTS (SELECT 1 FROM public.customer_subscriptions s JOIN public.service_plans p ON p.id = s.plan_id WHERE p.code = p_code);
$$;
REVOKE ALL ON FUNCTION service_plan_in_use(text) FROM PUBLIC;

ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','live-sessions','session-commands','password-commands','tts-endpoint','tts-commands','plans','plan-commands','tenant-wallets','unknown'));

DO $roles$
DECLARE plans_role text := 'platform_admin_plans_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = plans_role) THEN
        EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', plans_role);
    END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', plans_role);
    EXECUTE format('GRANT SELECT ON service_plans TO %I', plans_role);
    -- Column grants: never id, created_at, updated_at, catalog_version or features; the code only at creation, and
    -- product_kind and entitlements never change after creation.
    EXECUTE format('GRANT INSERT (code, name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count, is_active, is_featured, checkout_enabled, sort_order, product_kind, live_credit_minutes, credit_granted, credit_validity_seconds, badge, value_note, cta_label, benefit_groups, entitlements, eligibility_rank) ON service_plans TO %I', plans_role);
    EXECUTE format('GRANT UPDATE (name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count, is_active, is_featured, checkout_enabled, sort_order, live_credit_minutes, credit_granted, credit_validity_seconds, badge, value_note, cta_label, benefit_groups, eligibility_rank) ON service_plans TO %I', plans_role);
    EXECUTE format('GRANT SELECT, INSERT ON service_plan_history TO %I', plans_role);
    EXECUTE format('GRANT USAGE ON SEQUENCE service_plan_history_id_seq TO %I', plans_role);
    EXECUTE format('GRANT EXECUTE ON FUNCTION service_plan_in_use(text) TO %I', plans_role);
END $roles$;
