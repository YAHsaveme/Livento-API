-- Platform administrators may create and manage PRIVATE avatars (owner_tenant_id set: visible only to that workspace).
-- Additive: one more INSERT column grant, the three row policies of the restricted avatar role widened from "platform rows
-- only" to "all rows", and workspace erasure made possible for a workspace that owns a managed avatar.
-- Everything that protects the rows stays in the database triggers of 000082: slug and owner never change, a referenced avatar
-- keeps its provider reference, platform avatars are never hard deleted and the last active PLATFORM avatar can never be hidden.
SET LOCAL lock_timeout = '5s';

DO $grant$
DECLARE avatar_role text := 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = avatar_role) THEN
        RAISE EXCEPTION 'the platform avatar role from migration 000082 is missing';
    END IF;
    EXECUTE format('GRANT INSERT (owner_tenant_id) ON avatar_catalog TO %I', avatar_role);
    EXECUTE format('DROP POLICY IF EXISTS avatar_catalog_platform_admin_select ON public.avatar_catalog');
    EXECUTE format('DROP POLICY IF EXISTS avatar_catalog_platform_admin_insert ON public.avatar_catalog');
    EXECUTE format('DROP POLICY IF EXISTS avatar_catalog_platform_admin_update ON public.avatar_catalog');
    EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_select ON public.avatar_catalog FOR SELECT TO %I USING (true)', avatar_role);
    EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_insert ON public.avatar_catalog FOR INSERT TO %I WITH CHECK (true)', avatar_role);
    EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_update ON public.avatar_catalog FOR UPDATE TO %I USING (true) WITH CHECK (true)', avatar_role);
END $grant$;

-- Workspace erasure: a private avatar goes with its tenant (avatar_catalog.owner_tenant_id ON DELETE CASCADE), and so must the
-- change history that now exists for it. The history stays append-only for every avatar that still exists: a row may be
-- deleted only when its avatar row is already gone, which only the foreign-key cascade can produce.
ALTER TABLE avatar_catalog_history DROP CONSTRAINT IF EXISTS avatar_catalog_history_avatar_id_fkey;
ALTER TABLE avatar_catalog_history ADD CONSTRAINT avatar_catalog_history_avatar_id_fkey
    FOREIGN KEY (avatar_id) REFERENCES avatar_catalog(id) ON DELETE CASCADE;

CREATE OR REPLACE FUNCTION avatar_catalog_history_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF NOT EXISTS (SELECT 1 FROM public.avatar_catalog WHERE id = OLD.avatar_id) THEN
            RETURN OLD;
        END IF;
    END IF;
    RAISE EXCEPTION 'avatar catalog history is append-only';
END; $$;
