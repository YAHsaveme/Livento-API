-- Product, viewer, and AI context schema.
-- These tables keep product facts and viewer context tenant-scoped before the
-- backend forwards a compact, auditable context payload to the AI Runtime.

CREATE TABLE product_catalog_items (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    external_product_id VARCHAR(255),
    sku VARCHAR(128),
    slug VARCHAR(255),
    name VARCHAR(255) NOT NULL,
    short_description TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    brand VARCHAR(255),
    category VARCHAR(255),
    tags TEXT[] NOT NULL DEFAULT '{}'::text[],
    status VARCHAR(50) NOT NULL DEFAULT 'draft',
    language VARCHAR(16) NOT NULL DEFAULT 'vi',
    primary_image_url TEXT,
    landing_url TEXT,
    ai_visibility VARCHAR(50) NOT NULL DEFAULT 'summary',
    ai_summary TEXT NOT NULL DEFAULT '',
    ai_sales_notes TEXT NOT NULL DEFAULT '',
    policy_notes TEXT NOT NULL DEFAULT '',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by UUID REFERENCES users(id),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT product_catalog_items_status_check CHECK (
        status IN ('draft', 'active', 'archived', 'out_of_stock')
    ),
    CONSTRAINT product_catalog_items_ai_visibility_check CHECK (
        ai_visibility IN ('hidden', 'summary', 'full')
    )
);

CREATE UNIQUE INDEX idx_product_catalog_items_tenant_sku
    ON product_catalog_items (tenant_id, sku)
    WHERE sku IS NOT NULL;

CREATE UNIQUE INDEX idx_product_catalog_items_tenant_external
    ON product_catalog_items (tenant_id, external_product_id)
    WHERE external_product_id IS NOT NULL;

CREATE INDEX idx_product_catalog_items_tenant_status
    ON product_catalog_items (tenant_id, status, updated_at DESC);

CREATE INDEX idx_product_catalog_items_tenant_slug
    ON product_catalog_items (tenant_id, slug)
    WHERE slug IS NOT NULL;

CREATE INDEX idx_product_catalog_items_search
    ON product_catalog_items
    USING GIN (
        to_tsvector(
            'simple',
            coalesce(name, '') || ' ' ||
            coalesce(sku, '') || ' ' ||
            coalesce(brand, '') || ' ' ||
            coalesce(category, '') || ' ' ||
            coalesce(ai_summary, '')
        )
    );

CREATE TRIGGER trg_product_catalog_items_updated_at
BEFORE UPDATE ON product_catalog_items
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE product_catalog_items ENABLE ROW LEVEL SECURITY;

CREATE POLICY product_catalog_items_tenant_isolation ON product_catalog_items
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE product_variants (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    product_id UUID NOT NULL REFERENCES product_catalog_items(id) ON DELETE CASCADE,
    external_variant_id VARCHAR(255),
    sku VARCHAR(128),
    name VARCHAR(255) NOT NULL DEFAULT '',
    option_values JSONB NOT NULL DEFAULT '{}'::jsonb,
    status VARCHAR(50) NOT NULL DEFAULT 'active',
    price_amount NUMERIC(14, 2),
    compare_at_amount NUMERIC(14, 2),
    currency CHAR(3) NOT NULL DEFAULT 'VND',
    inventory_quantity INTEGER,
    inventory_policy VARCHAR(50) NOT NULL DEFAULT 'deny',
    barcode VARCHAR(128),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT product_variants_status_check CHECK (
        status IN ('active', 'inactive', 'archived', 'out_of_stock')
    ),
    CONSTRAINT product_variants_inventory_policy_check CHECK (
        inventory_policy IN ('deny', 'continue', 'preorder')
    ),
    CONSTRAINT product_variants_price_amount_check CHECK (
        price_amount IS NULL OR price_amount >= 0
    ),
    CONSTRAINT product_variants_compare_at_amount_check CHECK (
        compare_at_amount IS NULL OR compare_at_amount >= 0
    ),
    CONSTRAINT product_variants_inventory_quantity_check CHECK (
        inventory_quantity IS NULL OR inventory_quantity >= 0
    )
);

CREATE UNIQUE INDEX idx_product_variants_tenant_sku
    ON product_variants (tenant_id, sku)
    WHERE sku IS NOT NULL;

CREATE UNIQUE INDEX idx_product_variants_tenant_external
    ON product_variants (tenant_id, external_variant_id)
    WHERE external_variant_id IS NOT NULL;

CREATE INDEX idx_product_variants_product
    ON product_variants (tenant_id, product_id, status);

CREATE TRIGGER trg_product_variants_updated_at
BEFORE UPDATE ON product_variants
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE product_variants ENABLE ROW LEVEL SECURITY;

CREATE POLICY product_variants_tenant_isolation ON product_variants
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE product_inventory_snapshots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    product_id UUID NOT NULL REFERENCES product_catalog_items(id) ON DELETE CASCADE,
    variant_id UUID REFERENCES product_variants(id) ON DELETE CASCADE,
    source VARCHAR(100) NOT NULL DEFAULT 'manual',
    available_quantity INTEGER NOT NULL DEFAULT 0,
    reserved_quantity INTEGER NOT NULL DEFAULT 0,
    low_stock_threshold INTEGER,
    captured_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    CONSTRAINT product_inventory_snapshots_available_check CHECK (available_quantity >= 0),
    CONSTRAINT product_inventory_snapshots_reserved_check CHECK (reserved_quantity >= 0),
    CONSTRAINT product_inventory_snapshots_threshold_check CHECK (
        low_stock_threshold IS NULL OR low_stock_threshold >= 0
    )
);

CREATE INDEX idx_product_inventory_snapshots_latest
    ON product_inventory_snapshots (tenant_id, product_id, variant_id, captured_at DESC);

ALTER TABLE product_inventory_snapshots ENABLE ROW LEVEL SECURITY;

CREATE POLICY product_inventory_snapshots_tenant_isolation ON product_inventory_snapshots
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE product_claims (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    product_id UUID NOT NULL REFERENCES product_catalog_items(id) ON DELETE CASCADE,
    claim_type VARCHAR(50) NOT NULL DEFAULT 'feature',
    claim_text TEXT NOT NULL,
    status VARCHAR(50) NOT NULL DEFAULT 'draft',
    locale VARCHAR(16) NOT NULL DEFAULT 'vi',
    source_url TEXT,
    evidence JSONB NOT NULL DEFAULT '{}'::jsonb,
    valid_from TIMESTAMP WITH TIME ZONE,
    valid_until TIMESTAMP WITH TIME ZONE,
    created_by UUID REFERENCES users(id),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT product_claims_type_check CHECK (
        claim_type IN (
            'feature',
            'benefit',
            'ingredient',
            'usage',
            'warranty',
            'shipping',
            'promotion',
            'compliance',
            'limitation',
            'faq'
        )
    ),
    CONSTRAINT product_claims_status_check CHECK (
        status IN ('draft', 'approved', 'rejected', 'expired', 'archived')
    ),
    CONSTRAINT product_claims_valid_window_check CHECK (
        valid_until IS NULL OR valid_from IS NULL OR valid_until > valid_from
    )
);

CREATE INDEX idx_product_claims_product_status
    ON product_claims (tenant_id, product_id, status, updated_at DESC);

CREATE INDEX idx_product_claims_active
    ON product_claims (tenant_id, product_id, valid_until)
    WHERE status = 'approved';

CREATE TRIGGER trg_product_claims_updated_at
BEFORE UPDATE ON product_claims
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE product_claims ENABLE ROW LEVEL SECURITY;

CREATE POLICY product_claims_tenant_isolation ON product_claims
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE product_media_assets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    product_id UUID NOT NULL REFERENCES product_catalog_items(id) ON DELETE CASCADE,
    variant_id UUID REFERENCES product_variants(id) ON DELETE CASCADE,
    media_type VARCHAR(50) NOT NULL DEFAULT 'image',
    url TEXT NOT NULL,
    alt_text TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT product_media_assets_type_check CHECK (
        media_type IN ('image', 'video', 'thumbnail', 'manual', 'certificate')
    )
);

CREATE INDEX idx_product_media_assets_product
    ON product_media_assets (tenant_id, product_id, sort_order ASC, created_at ASC);

ALTER TABLE product_media_assets ENABLE ROW LEVEL SECURITY;

CREATE POLICY product_media_assets_tenant_isolation ON product_media_assets
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE stream_session_products (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    product_id UUID NOT NULL REFERENCES product_catalog_items(id) ON DELETE RESTRICT,
    variant_id UUID REFERENCES product_variants(id) ON DELETE SET NULL,
    display_order INTEGER NOT NULL DEFAULT 0,
    is_featured BOOLEAN NOT NULL DEFAULT FALSE,
    segment_key VARCHAR(255),
    live_price_amount NUMERIC(14, 2),
    live_currency CHAR(3),
    live_promotion_text TEXT,
    promotion_valid_until TIMESTAMP WITH TIME ZONE,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (tenant_id, session_id, product_id),
    CONSTRAINT stream_session_products_live_price_check CHECK (
        live_price_amount IS NULL OR live_price_amount >= 0
    )
);

CREATE INDEX idx_stream_session_products_session
    ON stream_session_products (tenant_id, session_id, display_order ASC, created_at ASC);

CREATE INDEX idx_stream_session_products_featured
    ON stream_session_products (tenant_id, session_id, is_featured)
    WHERE is_featured = TRUE;

CREATE TRIGGER trg_stream_session_products_updated_at
BEFORE UPDATE ON stream_session_products
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE stream_session_products ENABLE ROW LEVEL SECURITY;

CREATE POLICY stream_session_products_tenant_isolation ON stream_session_products
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE viewer_profiles (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    platform VARCHAR(50) NOT NULL DEFAULT 'tiktok',
    platform_user_id VARCHAR(255) NOT NULL,
    username VARCHAR(255),
    display_name VARCHAR(255),
    avatar_url TEXT,
    locale VARCHAR(16),
    timezone VARCHAR(64),
    first_seen_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    engagement_score NUMERIC(8, 2) NOT NULL DEFAULT 0,
    loyalty_tier VARCHAR(100),
    is_vip BOOLEAN NOT NULL DEFAULT FALSE,
    is_moderator BOOLEAN NOT NULL DEFAULT FALSE,
    ai_consent_status VARCHAR(50) NOT NULL DEFAULT 'unknown',
    pii_classification VARCHAR(50) NOT NULL DEFAULT 'pseudonymous',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT viewer_profiles_platform_check CHECK (
        platform IN ('tiktok', 'facebook', 'youtube', 'simulator', 'custom')
    ),
    CONSTRAINT viewer_profiles_ai_consent_check CHECK (
        ai_consent_status IN ('unknown', 'opted_in', 'opted_out')
    ),
    CONSTRAINT viewer_profiles_pii_classification_check CHECK (
        pii_classification IN ('public', 'pseudonymous', 'restricted')
    ),
    CONSTRAINT viewer_profiles_engagement_score_check CHECK (engagement_score >= 0)
);

CREATE UNIQUE INDEX idx_viewer_profiles_platform_user
    ON viewer_profiles (tenant_id, platform, platform_user_id);

CREATE INDEX idx_viewer_profiles_tenant_last_seen
    ON viewer_profiles (tenant_id, last_seen_at DESC);

CREATE TRIGGER trg_viewer_profiles_updated_at
BEFORE UPDATE ON viewer_profiles
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE viewer_profiles ENABLE ROW LEVEL SECURITY;

CREATE POLICY viewer_profiles_tenant_isolation ON viewer_profiles
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE viewer_product_signals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    viewer_id UUID NOT NULL REFERENCES viewer_profiles(id) ON DELETE CASCADE,
    session_id UUID REFERENCES stream_sessions(id) ON DELETE SET NULL,
    product_id UUID REFERENCES product_catalog_items(id) ON DELETE SET NULL,
    variant_id UUID REFERENCES product_variants(id) ON DELETE SET NULL,
    signal_type VARCHAR(50) NOT NULL,
    signal_strength INTEGER NOT NULL DEFAULT 50,
    source_event_id VARCHAR(255),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT viewer_product_signals_type_check CHECK (
        signal_type IN (
            'viewed',
            'asked',
            'liked',
            'shared',
            'gifted',
            'purchase_intent',
            'purchased',
            'refunded',
            'followed'
        )
    ),
    CONSTRAINT viewer_product_signals_strength_check CHECK (
        signal_strength BETWEEN 0 AND 100
    )
);

CREATE INDEX idx_viewer_product_signals_viewer
    ON viewer_product_signals (tenant_id, viewer_id, occurred_at DESC);

CREATE INDEX idx_viewer_product_signals_session
    ON viewer_product_signals (tenant_id, session_id, occurred_at DESC)
    WHERE session_id IS NOT NULL;

CREATE INDEX idx_viewer_product_signals_product
    ON viewer_product_signals (tenant_id, product_id, occurred_at DESC)
    WHERE product_id IS NOT NULL;

ALTER TABLE viewer_product_signals ENABLE ROW LEVEL SECURITY;

CREATE POLICY viewer_product_signals_tenant_isolation ON viewer_product_signals
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE ai_context_snapshots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID REFERENCES stream_sessions(id) ON DELETE SET NULL,
    request_id VARCHAR(255) NOT NULL,
    idempotency_key VARCHAR(512) NOT NULL,
    source_event_id VARCHAR(255),
    viewer_profile_id UUID REFERENCES viewer_profiles(id) ON DELETE SET NULL,
    context_version INTEGER NOT NULL DEFAULT 1,
    status VARCHAR(50) NOT NULL DEFAULT 'created',
    context_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    context_hash CHAR(64) NOT NULL,
    expires_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_context_snapshots_status_check CHECK (
        status IN ('created', 'sent', 'skipped', 'failed')
    ),
    CONSTRAINT ai_context_snapshots_hash_check CHECK (context_hash ~ '^[0-9a-f]{64}$')
);

CREATE UNIQUE INDEX idx_ai_context_snapshots_request
    ON ai_context_snapshots (tenant_id, request_id);

CREATE INDEX idx_ai_context_snapshots_idempotency
    ON ai_context_snapshots (tenant_id, idempotency_key, created_at DESC);

CREATE INDEX idx_ai_context_snapshots_session
    ON ai_context_snapshots (tenant_id, session_id, created_at DESC)
    WHERE session_id IS NOT NULL;

ALTER TABLE ai_context_snapshots ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_context_snapshots_tenant_isolation ON ai_context_snapshots
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE ai_context_snapshot_products (
    snapshot_id UUID NOT NULL REFERENCES ai_context_snapshots(id) ON DELETE CASCADE,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    product_id UUID NOT NULL REFERENCES product_catalog_items(id) ON DELETE CASCADE,
    variant_id UUID REFERENCES product_variants(id) ON DELETE SET NULL,
    position INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (snapshot_id, product_id),
    CONSTRAINT ai_context_snapshot_products_position_check CHECK (position >= 0)
);

CREATE INDEX idx_ai_context_snapshot_products_product
    ON ai_context_snapshot_products (tenant_id, product_id, created_at DESC);

ALTER TABLE ai_context_snapshot_products ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_context_snapshot_products_tenant_isolation ON ai_context_snapshot_products
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
