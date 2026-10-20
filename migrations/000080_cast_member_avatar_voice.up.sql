-- Per-session avatar and voice (decision: the merchant picks them in the create-session steps).
-- NULL keeps the previous behaviour: the avatar pinned on the host config (ai_host_configs.avatar_catalog_id), then the
-- Runtime default, and the voice stored on the host config.
ALTER TABLE stream_session_cast_members
    ADD COLUMN avatar_catalog_id UUID REFERENCES avatar_catalog(id) ON DELETE RESTRICT,
    ADD COLUMN voice_id VARCHAR(128),
    ADD CONSTRAINT stream_session_cast_members_voice_check
        CHECK (voice_id IS NULL OR char_length(btrim(voice_id)) BETWEEN 1 AND 128);

CREATE INDEX idx_stream_session_cast_members_avatar_catalog_id
    ON stream_session_cast_members (avatar_catalog_id)
    WHERE avatar_catalog_id IS NOT NULL;
