-- Drops the green-screen key; its avatars go back to the plain layout. Idempotent.
SET LOCAL lock_timeout = '5s';
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_chroma_key_check;
ALTER TABLE avatar_catalog DROP COLUMN IF EXISTS chroma_key;
