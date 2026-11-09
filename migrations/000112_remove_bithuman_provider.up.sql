-- bitHuman avatar provider is dropped (LemonSlice stays; Simli and the wave-2 providers keep working).
-- Production already has 000098/000099 applied; this migration only removes bitHuman data and tightens the two CHECKs.
-- Destructive for bitHuman rows only: a bitHuman connection (its ciphertext key) and every private avatar that uses it are deleted.
-- References from host configs / session cast members are cleared first (both columns are nullable: NULL falls back to the
-- default avatar) because their foreign keys are ON DELETE RESTRICT. Private avatars may be hard deleted (000082 trigger);
-- avatar_catalog_history rows cascade (000091). Idempotent: a second run finds nothing to delete and re-creates the same CHECKs.
SET LOCAL lock_timeout = '5s';

UPDATE ai_host_configs SET avatar_catalog_id = NULL
 WHERE avatar_catalog_id IN (SELECT id FROM avatar_catalog WHERE kind = 'bithuman_agent');
UPDATE stream_session_cast_members SET avatar_catalog_id = NULL
 WHERE avatar_catalog_id IN (SELECT id FROM avatar_catalog WHERE kind = 'bithuman_agent');

DELETE FROM avatar_catalog WHERE kind = 'bithuman_agent';
DELETE FROM tenant_avatar_connections WHERE provider = 'bithuman';

ALTER TABLE tenant_avatar_connections DROP CONSTRAINT IF EXISTS tenant_avatar_connections_provider_check;
ALTER TABLE tenant_avatar_connections ADD CONSTRAINT tenant_avatar_connections_provider_check
    CHECK (provider IN ('lemonslice', 'simli', 'beyondpresence', 'tavus', 'anam', 'runway'));

ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_kind_check;
ALTER TABLE avatar_catalog ADD CONSTRAINT avatar_catalog_kind_check
    CHECK (kind IN ('lemonslice_agent', 'lemonslice_image', 'simli_face',
                    'beyondpresence_avatar', 'tavus_face', 'anam_avatar', 'runway_avatar'));
