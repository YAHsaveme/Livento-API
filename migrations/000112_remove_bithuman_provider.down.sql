-- Development rollback of 000112: restores the 000099 CHECK lists. Deleted bitHuman rows are NOT restored.
SET LOCAL lock_timeout = '5s';

ALTER TABLE tenant_avatar_connections DROP CONSTRAINT IF EXISTS tenant_avatar_connections_provider_check;
ALTER TABLE tenant_avatar_connections ADD CONSTRAINT tenant_avatar_connections_provider_check
    CHECK (provider IN ('lemonslice', 'simli', 'bithuman', 'beyondpresence', 'tavus', 'anam', 'runway'));

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_kind_check
    CHECK (kind IN ('lemonslice_agent', 'lemonslice_image', 'simli_face', 'bithuman_agent',
                    'beyondpresence_avatar', 'tavus_face', 'anam_avatar', 'runway_avatar'));
