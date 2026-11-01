-- BYOK avatar: a workspace brings its OWN avatar-provider account (LemonSlice, Simli, bitHuman), so the avatar cost is theirs.
-- Additive: one new tenant table, two new columns and a wider kind list on avatar_catalog. Existing rows and readers are
-- unchanged (platform avatars keep connection_id NULL and provider 'lemonslice').
--
-- The provider API key is stored ONLY as AES-256-GCM ciphertext (AAD = tenant_id|connection_id|provider, key id kept for
-- rotation). The secret columns are never selected by list/get queries. A soft delete wipes the ciphertext (CHECK below).
-- Written and read only by ai-connector-service. Every statement filters by tenant_id explicitly; RLS is ENABLE (not FORCE)
-- like 000015/000081/000097, so a tenant-scoped, non-owner role sees only rows of app.current_tenant.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS tenant_avatar_connections (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    label TEXT NOT NULL,
    -- nonce || ciphertext || tag. NULL exactly when the connection is deleted.
    secret_ciphertext BYTEA,
    secret_key_id TEXT,
    -- last 4 characters only, for display
    secret_hint TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'unverified',
    last_checked_at TIMESTAMPTZ,
    last_check_code TEXT,
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    -- target of the composite foreign key of avatar_catalog: an avatar can reference only a connection of its own tenant and provider
    CONSTRAINT tenant_avatar_connections_ref_unique UNIQUE (id, tenant_id, provider),
    CONSTRAINT tenant_avatar_connections_provider_check CHECK (provider IN ('lemonslice', 'simli', 'bithuman')),
    CONSTRAINT tenant_avatar_connections_label_check CHECK (char_length(btrim(label)) BETWEEN 1 AND 60),
    CONSTRAINT tenant_avatar_connections_hint_check CHECK (char_length(secret_hint) <= 4),
    CONSTRAINT tenant_avatar_connections_status_check CHECK (status IN ('unverified', 'valid', 'invalid', 'revoked')),
    CONSTRAINT tenant_avatar_connections_code_check CHECK (last_check_code IS NULL OR last_check_code IN ('ok', 'invalid_key', 'not_found', 'unknown', 'provider_error')),
    CONSTRAINT tenant_avatar_connections_key_id_check CHECK ((secret_ciphertext IS NULL) = (secret_key_id IS NULL)),
    -- soft delete wipes the secret; a live row always has one
    CONSTRAINT tenant_avatar_connections_wipe_check CHECK ((deleted_at IS NULL) = (secret_ciphertext IS NOT NULL)),
    CONSTRAINT tenant_avatar_connections_revoked_check CHECK ((deleted_at IS NULL) = (status <> 'revoked'))
);

CREATE INDEX IF NOT EXISTS idx_tenant_avatar_connections_live ON tenant_avatar_connections (tenant_id, created_at) WHERE deleted_at IS NULL;

DROP TRIGGER IF EXISTS trg_tenant_avatar_connections_updated_at ON tenant_avatar_connections;
CREATE TRIGGER trg_tenant_avatar_connections_updated_at
BEFORE UPDATE ON tenant_avatar_connections
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- At most 5 live connections per tenant, enforced by the database (the per-tenant advisory lock serializes concurrent inserts).
CREATE OR REPLACE FUNCTION tenant_avatar_connections_limit() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.deleted_at IS NULL THEN
        PERFORM pg_advisory_xact_lock(hashtextextended('tenant_avatar_connections:' || NEW.tenant_id::text, 0));
        IF (SELECT count(*) FROM public.tenant_avatar_connections WHERE tenant_id = NEW.tenant_id AND deleted_at IS NULL) >= 5 THEN
            RAISE EXCEPTION 'at most 5 avatar connections per workspace' USING ERRCODE = 'AC001';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
REVOKE ALL ON FUNCTION tenant_avatar_connections_limit() FROM PUBLIC;
DROP TRIGGER IF EXISTS tenant_avatar_connections_limit ON tenant_avatar_connections;
CREATE TRIGGER tenant_avatar_connections_limit BEFORE INSERT ON tenant_avatar_connections
    FOR EACH ROW EXECUTE FUNCTION tenant_avatar_connections_limit();

ALTER TABLE tenant_avatar_connections ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_avatar_connections_tenant_isolation ON tenant_avatar_connections;
CREATE POLICY tenant_avatar_connections_tenant_isolation ON tenant_avatar_connections
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
REVOKE ALL ON TABLE tenant_avatar_connections FROM PUBLIC;

-- Avatar catalog: a workspace's own avatar of another provider (or its own LemonSlice account) is a PRIVATE catalog row
-- (owner_tenant_id set) that references a connection. The provider is derived from the kind, so it can never disagree.
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_kind_check
    CHECK (kind IN ('lemonslice_agent', 'lemonslice_image', 'simli_face', 'bithuman_agent'));

ALTER TABLE avatar_catalog
    ADD COLUMN IF NOT EXISTS provider TEXT GENERATED ALWAYS AS (
        CASE kind WHEN 'simli_face' THEN 'simli' WHEN 'bithuman_agent' THEN 'bithuman' ELSE 'lemonslice' END
    ) STORED,
    ADD COLUMN IF NOT EXISTS connection_id UUID;

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_connection_owner_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_connection_owner_check
    CHECK (connection_id IS NULL OR owner_tenant_id IS NOT NULL);
-- simli / bitHuman avatars exist only with a tenant connection (the platform has no account there)
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_byok_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_byok_kind_check
    CHECK (kind IN ('lemonslice_agent', 'lemonslice_image') OR connection_id IS NOT NULL);

-- Same tenant AND same provider as the connection (MATCH SIMPLE: platform rows with connection_id NULL are not checked).
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_connection_fk;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_connection_fk
    FOREIGN KEY (connection_id, owner_tenant_id, provider)
    REFERENCES tenant_avatar_connections (id, tenant_id, provider);

CREATE INDEX IF NOT EXISTS idx_avatar_catalog_connection ON avatar_catalog (connection_id) WHERE connection_id IS NOT NULL;
-- one live registration of a provider avatar id per workspace
CREATE UNIQUE INDEX IF NOT EXISTS uq_avatar_catalog_byok_ref ON avatar_catalog (owner_tenant_id, provider, provider_ref)
    WHERE connection_id IS NOT NULL AND status <> 'retired';
