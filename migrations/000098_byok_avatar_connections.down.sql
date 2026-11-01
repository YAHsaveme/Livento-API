-- Development rollback of 000098. Refuses (foreign keys) while a session still references a BYOK avatar.
SET LOCAL lock_timeout = '5s';

DELETE FROM avatar_catalog WHERE connection_id IS NOT NULL OR kind IN ('simli_face', 'bithuman_agent');

DROP INDEX IF EXISTS uq_avatar_catalog_byok_ref;
DROP INDEX IF EXISTS idx_avatar_catalog_connection;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_connection_fk;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_byok_kind_check;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_connection_owner_check;
ALTER TABLE avatar_catalog DROP COLUMN IF EXISTS connection_id, DROP COLUMN IF EXISTS provider;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_kind_check CHECK (kind IN ('lemonslice_agent', 'lemonslice_image'));

DROP TABLE IF EXISTS tenant_avatar_connections;
DROP FUNCTION IF EXISTS tenant_avatar_connections_limit();
