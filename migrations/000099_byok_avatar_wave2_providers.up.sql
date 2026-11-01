-- BYOK avatar wave 2: four more providers (beyondpresence, tavus, anam, runway) and a generic avatar_params object
-- for the extra identifiers some providers need (tavus pal_id, anam avatar_model, runway kind).
-- Additive. Existing rows are unchanged: params default to '{}', their provider value is recomputed identically.
-- The key whitelist per provider lives in Go validation; the database enforces only the SHAPE (object, <= 4 keys, string
-- values of a safe pattern). Triggers/grants of 000079/000082/000091 stay; the AV001 guard additionally freezes avatar_params
-- of an avatar that a host config or session cast member references.
SET LOCAL lock_timeout = '5s';

ALTER TABLE tenant_avatar_connections DROP CONSTRAINT IF EXISTS tenant_avatar_connections_provider_check;
ALTER TABLE tenant_avatar_connections ADD CONSTRAINT tenant_avatar_connections_provider_check
    CHECK (provider IN ('lemonslice', 'simli', 'bithuman', 'beyondpresence', 'tavus', 'anam', 'runway'));

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_kind_check
    CHECK (kind IN ('lemonslice_agent', 'lemonslice_image', 'simli_face', 'bithuman_agent',
                    'beyondpresence_avatar', 'tavus_face', 'anam_avatar', 'runway_avatar'));

-- provider is a stored generated column: its expression cannot be altered in place, so rebuild it together with the two
-- objects that depend on it (composite FK to the connection, unique registration index).
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_connection_fk;
DROP INDEX IF EXISTS uq_avatar_catalog_byok_ref;
ALTER TABLE avatar_catalog DROP COLUMN IF EXISTS provider;
ALTER TABLE avatar_catalog
    ADD COLUMN provider TEXT GENERATED ALWAYS AS (
        CASE kind WHEN 'simli_face' THEN 'simli' WHEN 'bithuman_agent' THEN 'bithuman'
                  WHEN 'beyondpresence_avatar' THEN 'beyondpresence' WHEN 'tavus_face' THEN 'tavus'
                  WHEN 'anam_avatar' THEN 'anam' WHEN 'runway_avatar' THEN 'runway' ELSE 'lemonslice' END
    ) STORED;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_connection_fk
    FOREIGN KEY (connection_id, owner_tenant_id, provider)
    REFERENCES tenant_avatar_connections (id, tenant_id, provider);
CREATE UNIQUE INDEX IF NOT EXISTS uq_avatar_catalog_byok_ref ON avatar_catalog (owner_tenant_id, provider, provider_ref)
    WHERE connection_id IS NOT NULL AND status <> 'retired';

CREATE OR REPLACE FUNCTION avatar_params_valid(p jsonb) RETURNS boolean
    LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_typeof(p) = 'object'
       AND (SELECT count(*) FROM jsonb_object_keys(p)) <= 4
       AND NOT EXISTS (SELECT 1 FROM jsonb_each(p) e
                       WHERE jsonb_typeof(e.value) <> 'string' OR (e.value #>> '{}') !~ '^[A-Za-z0-9_.-]{1,64}$');
$$;

ALTER TABLE avatar_catalog ADD COLUMN IF NOT EXISTS avatar_params JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_params_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_params_check CHECK (avatar_params_valid(avatar_params));
-- only BYOK rows carry params
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_params_byok_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_params_byok_check
    CHECK (avatar_params = '{}'::jsonb OR connection_id IS NOT NULL);

CREATE OR REPLACE FUNCTION avatar_catalog_guard_update() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.slug IS DISTINCT FROM OLD.slug
       OR NEW.owner_tenant_id IS DISTINCT FROM OLD.owner_tenant_id OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'avatar slug and owner are immutable' USING ERRCODE = 'AV002';
    END IF;
    IF NEW.provider_ref IS DISTINCT FROM OLD.provider_ref OR NEW.kind IS DISTINCT FROM OLD.kind
       OR NEW.avatar_params IS DISTINCT FROM OLD.avatar_params THEN
        PERFORM 1 FROM public.avatar_catalog WHERE id = OLD.id FOR UPDATE;
        IF EXISTS (SELECT 1 FROM public.ai_host_configs WHERE avatar_catalog_id = OLD.id)
           OR EXISTS (SELECT 1 FROM public.stream_session_cast_members WHERE avatar_catalog_id = OLD.id) THEN
            RAISE EXCEPTION 'a referenced avatar keeps its provider reference and kind' USING ERRCODE = 'AV001';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
REVOKE ALL ON FUNCTION avatar_catalog_guard_update() FROM PUBLIC;
