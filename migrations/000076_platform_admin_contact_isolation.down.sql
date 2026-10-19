SET LOCAL lock_timeout = '5s';
-- The appended view columns and mask functions stay (a view cannot drop columns while later
-- views read it; migration 62's down removes them with the view). Only the access change is undone.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
BEGIN
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('SET ROLE %I', owner_role);
    DROP FUNCTION IF EXISTS public.platform_admin_reveal_contact(uuid, uuid, text);
    EXECUTE format('GRANT SELECT ON public.platform_admin_customers_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE SELECT (disclosure_id, customer_id, contact_field, outcome, recorded_at) ON public.platform_admin_contact_disclosure_audit FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
