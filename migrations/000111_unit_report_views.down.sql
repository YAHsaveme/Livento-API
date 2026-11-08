SET LOCAL lock_timeout = '5s';
DROP VIEW IF EXISTS public.platform_admin_unit_usage_v1;
DROP VIEW IF EXISTS public.platform_admin_unit_sales_v1;
DO $mig$
DECLARE owner_role text := 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
BEGIN
    IF to_regclass('public.unit_wallet_ledger') IS NOT NULL THEN
        DROP POLICY IF EXISTS platform_admin_units_select ON public.unit_wallet_ledger;
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = owner_role) THEN
            EXECUTE format('REVOKE SELECT ON public.unit_wallet_ledger FROM %I', owner_role);
        END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = owner_role) AND EXISTS (
        SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_orders' AND column_name = 'photo_units_granted') THEN
        EXECUTE format('REVOKE SELECT (photo_units_granted, video_units_granted) ON public.payment_orders FROM %I', owner_role);
    END IF;
END $mig$;
