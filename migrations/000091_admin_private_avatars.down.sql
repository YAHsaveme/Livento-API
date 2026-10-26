-- Back to platform-only administration. Private avatars already created stay in the table (the customer catalog still
-- shows them to their workspace); only the administrator role loses the ability to create or see them, and the history of an
-- avatar again blocks its deletion.
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION avatar_catalog_history_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'avatar catalog history is append-only'; END; $$;

ALTER TABLE avatar_catalog_history DROP CONSTRAINT IF EXISTS avatar_catalog_history_avatar_id_fkey;
ALTER TABLE avatar_catalog_history ADD CONSTRAINT avatar_catalog_history_avatar_id_fkey
    FOREIGN KEY (avatar_id) REFERENCES avatar_catalog(id) ON DELETE RESTRICT;

DO $revoke$
DECLARE avatar_role text := 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = avatar_role) THEN
        EXECUTE format('REVOKE INSERT (owner_tenant_id) ON avatar_catalog FROM %I', avatar_role);
        EXECUTE format('DROP POLICY IF EXISTS avatar_catalog_platform_admin_select ON public.avatar_catalog');
        EXECUTE format('DROP POLICY IF EXISTS avatar_catalog_platform_admin_insert ON public.avatar_catalog');
        EXECUTE format('DROP POLICY IF EXISTS avatar_catalog_platform_admin_update ON public.avatar_catalog');
        EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_select ON public.avatar_catalog FOR SELECT TO %I USING (owner_tenant_id IS NULL)', avatar_role);
        EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_insert ON public.avatar_catalog FOR INSERT TO %I WITH CHECK (owner_tenant_id IS NULL)', avatar_role);
        EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_update ON public.avatar_catalog FOR UPDATE TO %I USING (owner_tenant_id IS NULL) WITH CHECK (owner_tenant_id IS NULL)', avatar_role);
    END IF;
END $revoke$;
