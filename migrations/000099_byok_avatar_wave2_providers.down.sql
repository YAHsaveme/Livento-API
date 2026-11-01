-- Development rollback of 000099. Refuses (foreign keys) while a session still references a wave-2 BYOK avatar.
SET LOCAL lock_timeout = '5s';

DELETE FROM avatar_catalog WHERE kind IN ('beyondpresence_avatar', 'tavus_face', 'anam_avatar', 'runway_avatar');
DELETE FROM tenant_avatar_connections WHERE provider IN ('beyondpresence', 'tavus', 'anam', 'runway');

CREATE OR REPLACE FUNCTION avatar_catalog_guard_update() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.slug IS DISTINCT FROM OLD.slug
       OR NEW.owner_tenant_id IS DISTINCT FROM OLD.owner_tenant_id OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'avatar slug and owner are immutable' USING ERRCODE = 'AV002';
    END IF;
    IF NEW.provider_ref IS DISTINCT FROM OLD.provider_ref OR NEW.kind IS DISTINCT FROM OLD.kind THEN
        PERFORM 1 FROM public.avatar_catalog WHERE id = OLD.id FOR UPDATE;
        IF EXISTS (SELECT 1 FROM public.ai_host_configs WHERE avatar_catalog_id = OLD.id)
           OR EXISTS (SELECT 1 FROM public.stream_session_cast_members WHERE avatar_catalog_id = OLD.id) THEN
            RAISE EXCEPTION 'a referenced avatar keeps its provider reference and kind' USING ERRCODE = 'AV001';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
REVOKE ALL ON FUNCTION avatar_catalog_guard_update() FROM PUBLIC;

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_params_byok_check;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_params_check;
ALTER TABLE avatar_catalog DROP COLUMN IF EXISTS avatar_params;
DROP FUNCTION IF EXISTS avatar_params_valid(jsonb);

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_connection_fk;
DROP INDEX IF EXISTS uq_avatar_catalog_byok_ref;
ALTER TABLE avatar_catalog DROP COLUMN IF EXISTS provider;
ALTER TABLE avatar_catalog
    ADD COLUMN provider TEXT GENERATED ALWAYS AS (
        CASE kind WHEN 'simli_face' THEN 'simli' WHEN 'bithuman_agent' THEN 'bithuman' ELSE 'lemonslice' END
    ) STORED;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_connection_fk
    FOREIGN KEY (connection_id, owner_tenant_id, provider)
    REFERENCES tenant_avatar_connections (id, tenant_id, provider);
CREATE UNIQUE INDEX IF NOT EXISTS uq_avatar_catalog_byok_ref ON avatar_catalog (owner_tenant_id, provider, provider_ref)
    WHERE connection_id IS NOT NULL AND status <> 'retired';

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_kind_check
    CHECK (kind IN ('lemonslice_agent', 'lemonslice_image', 'simli_face', 'bithuman_agent'));
ALTER TABLE tenant_avatar_connections DROP CONSTRAINT IF EXISTS tenant_avatar_connections_provider_check;
ALTER TABLE tenant_avatar_connections ADD CONSTRAINT tenant_avatar_connections_provider_check
    CHECK (provider IN ('lemonslice', 'simli', 'bithuman'));
