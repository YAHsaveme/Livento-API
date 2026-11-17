-- Green-screen avatars: avatar_catalog.chroma_key is the #RRGGBB background colour the egress layout page removes from the
-- avatar video (client-side chroma key). NULL, which is every existing row, keeps today's behaviour. Additive, idempotent.
-- The 000082/000099 guard freezes only provider_ref, kind and avatar_params of a referenced avatar, so chroma_key stays editable
-- for one that is in use. Readers use table-level SELECT; the restricted admin role's column grants are left untouched.
SET LOCAL lock_timeout = '5s';
ALTER TABLE avatar_catalog ADD COLUMN IF NOT EXISTS chroma_key TEXT;
ALTER TABLE avatar_catalog DROP CONSTRAINT IF EXISTS avatar_catalog_chroma_key_check;
ALTER TABLE avatar_catalog
    ADD CONSTRAINT avatar_catalog_chroma_key_check
        CHECK (chroma_key IS NULL OR chroma_key ~ '^#[0-9A-Fa-f]{6}$');
