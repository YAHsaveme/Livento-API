-- Platform avatar catalog (design: spec 04-implementation/AVATAR_CATALOG_DESIGN_2026-10-19.md, v2).
-- A row is a ready-to-use avatar. The VOICE is not part of it: the merchant's AI host keeps its own voice
-- (media_profile.voice_id) and each avatar only SUGGESTS one, so a merchant is never asked to choose from scratch.
-- Rows with owner_tenant_id NULL belong to the platform and are visible to everyone; a row with an owner is a private
-- avatar of that workspace (the later request-and-review flow). Not tenant data, so no tenant RLS policy.
CREATE TABLE avatar_catalog (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    slug VARCHAR(80) NOT NULL UNIQUE,
    display_name VARCHAR(120) NOT NULL,
    gender VARCHAR(32) NOT NULL,
    language VARCHAR(32) NOT NULL,
    thumbnail_url TEXT,
    kind VARCHAR(32) NOT NULL,
    provider_ref TEXT NOT NULL,
    suggested_voice_id VARCHAR(128),
    sample_line TEXT NOT NULL,
    tier VARCHAR(16) NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    sort_order INTEGER NOT NULL DEFAULT 0,
    min_plan_code VARCHAR(50),
    owner_tenant_id UUID REFERENCES tenants(id) ON DELETE CASCADE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT avatar_catalog_slug_format CHECK (slug ~ '^[a-z][a-z0-9-]{1,79}$'),
    CONSTRAINT avatar_catalog_kind_check CHECK (kind IN ('lemonslice_agent', 'lemonslice_image')),
    CONSTRAINT avatar_catalog_provider_ref_check CHECK (char_length(btrim(provider_ref)) BETWEEN 1 AND 2048),
    CONSTRAINT avatar_catalog_suggested_voice_check CHECK (suggested_voice_id IS NULL OR char_length(btrim(suggested_voice_id)) BETWEEN 1 AND 128),
    CONSTRAINT avatar_catalog_sample_line_check CHECK (char_length(btrim(sample_line)) BETWEEN 1 AND 1000),
    CONSTRAINT avatar_catalog_tier_check CHECK (tier IN ('standard', 'premium')),
    CONSTRAINT avatar_catalog_status_check CHECK (status IN ('active', 'hidden', 'retired')),
    CONSTRAINT avatar_catalog_sort_order_check CHECK (sort_order >= 0),
    CONSTRAINT avatar_catalog_min_plan_code_check CHECK (min_plan_code IS NULL OR min_plan_code ~ '^[a-z][a-z0-9_-]{1,49}$')
);

CREATE INDEX idx_avatar_catalog_owner ON avatar_catalog (owner_tenant_id) WHERE owner_tenant_id IS NOT NULL;

CREATE TRIGGER trg_avatar_catalog_updated_at
BEFORE UPDATE ON avatar_catalog
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Every service shares the application database role, which owns the tables its migrations create (service_plans is the
-- same case), so no per-service grant exists or is needed. Keep the table away from any other role.
REVOKE ALL ON TABLE avatar_catalog FROM PUBLIC;

ALTER TABLE ai_host_configs
    ADD COLUMN avatar_catalog_id UUID REFERENCES avatar_catalog(id) ON DELETE RESTRICT;

CREATE INDEX idx_ai_host_configs_avatar_catalog_id
    ON ai_host_configs (avatar_catalog_id)
    WHERE avatar_catalog_id IS NOT NULL;

INSERT INTO avatar_catalog (
    slug, display_name, gender, language, kind, provider_ref, suggested_voice_id,
    sample_line, tier, status, sort_order, min_plan_code
) VALUES
    (
        'nhat-anh', 'Nhật Anh', 'male', 'vi', 'lemonslice_agent', 'agent_093d2f9535db94ef', 'Hải Đăng',
        'Chào cả nhà, mình là Nhật Anh. Hôm nay mình sẽ cùng bạn khám phá những sản phẩm thật đáng thử nhé.',
        'standard', 'active', 10, NULL
    ),
    (
        'nu-mac-dinh', 'Nữ mặc định', 'female', 'vi', 'lemonslice_agent', 'agent_908a2978a90d7026', 'Trúc Ly',
        'Chào cả nhà, mình là Trúc Ly. Mình rất vui được giới thiệu những lựa chọn phù hợp cho bạn hôm nay.',
        'standard', 'active', 20, NULL
    );
