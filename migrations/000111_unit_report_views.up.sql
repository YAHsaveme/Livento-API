-- Reports: units SOLD per kind (what paid orders granted) and units USED per kind (the net of unit wallet consumptions and their
-- refunds), for the platform administrator reader. Two read-only views, same owner / ACL pattern as 000089: the view owner gets
-- the narrowest SELECT it needs (and a row policy where the table is FORCE row level security), the reader gets SELECT on the views.
-- Clawbacks of a refunded purchase are ledger consumptions keyed 'clawback:%': they take units back from the customer, they are
-- not usage, so the usage view leaves them out.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
BEGIN
    -- The A2 round trip replays this migration on chains that stop before the unit schema: nothing to project there.
    IF to_regclass('public.unit_wallet_ledger') IS NULL OR NOT EXISTS (
        SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_orders' AND column_name = 'photo_units_granted') THEN
        RAISE NOTICE 'unit report views skipped: the unit schema (000110) is not present';
        RETURN;
    END IF;
    IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role, reader_role)) <> 2 THEN
        RAISE EXCEPTION 'missing platform admin roles';
    END IF;
    EXECUTE format('GRANT SELECT (id, photo_units_granted, video_units_granted) ON public.payment_orders TO %I', owner_role);
    EXECUTE format('GRANT SELECT ON public.unit_wallet_ledger TO %I', owner_role);
    DROP POLICY IF EXISTS platform_admin_units_select ON public.unit_wallet_ledger;
    EXECUTE format('CREATE POLICY platform_admin_units_select ON public.unit_wallet_ledger FOR SELECT TO %I USING (true)', owner_role);

    -- Same shape as 000105: a migrator that is not a superuser holds the view owner only temporarily (WITH SET TRUE) and the owner
    -- gets CREATE on the schema for the duration, so the views are CREATED by the owner (no ownership transfer is needed).
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);

    CREATE OR REPLACE VIEW public.platform_admin_unit_sales_v1 WITH (security_barrier = true) AS
        SELECT id AS order_id, photo_units_granted AS photo_units, video_units_granted AS video_units FROM public.payment_orders;
    CREATE OR REPLACE VIEW public.platform_admin_unit_usage_v1 WITH (security_barrier = true) AS
        SELECT tenant_id AS merchant_id, unit_kind, entry_kind, amount, created_at FROM public.unit_wallet_ledger
        WHERE entry_kind IN ('consume', 'refund') AND idempotency_key NOT LIKE 'clawback:%';
    REVOKE ALL ON public.platform_admin_unit_sales_v1 FROM PUBLIC;
    REVOKE ALL ON public.platform_admin_unit_usage_v1 FROM PUBLIC;
    EXECUTE format('GRANT SELECT ON public.platform_admin_unit_sales_v1 TO %I', reader_role);
    EXECUTE format('GRANT SELECT ON public.platform_admin_unit_usage_v1 TO %I', reader_role);

    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
