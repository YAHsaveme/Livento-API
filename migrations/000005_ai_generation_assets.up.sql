-- AI generation artifacts and stream session asset attachments.
-- Artifacts store metadata for AI-generated media (uploaded to object storage).
-- stream_session_assets links ready artifacts to live sessions for playback.

CREATE TABLE scripts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    title VARCHAR(255) NOT NULL,
    language VARCHAR(10) NOT NULL DEFAULT 'vi',
    content TEXT NOT NULL,
    status VARCHAR(50) NOT NULL DEFAULT 'draft',
    created_by UUID REFERENCES users(id),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT scripts_status_check CHECK (
        status IN ('draft', 'submitted', 'approved', 'archived')
    )
);

CREATE INDEX idx_scripts_tenant_id ON scripts (tenant_id, created_at DESC);

CREATE TRIGGER trg_scripts_updated_at
BEFORE UPDATE ON scripts
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE scripts ENABLE ROW LEVEL SECURITY;

CREATE POLICY scripts_tenant_isolation ON scripts
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE generation_jobs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    script_id UUID REFERENCES scripts(id) ON DELETE SET NULL,
    ai_host_config_id UUID REFERENCES ai_host_configs(id) ON DELETE SET NULL,
    ai_job_id VARCHAR(255),
    status VARCHAR(50) NOT NULL DEFAULT 'queued',
    idempotency_key VARCHAR(255) NOT NULL,
    failure_reason TEXT,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by UUID REFERENCES users(id),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT generation_jobs_status_check CHECK (
        status IN ('queued', 'processing', 'completed', 'failed', 'cancelled')
    ),
    CONSTRAINT generation_jobs_idempotency_unique UNIQUE (tenant_id, idempotency_key)
);

CREATE INDEX idx_generation_jobs_tenant_status ON generation_jobs (tenant_id, status, created_at DESC);
CREATE INDEX idx_generation_jobs_ai_job_id ON generation_jobs (ai_job_id) WHERE ai_job_id IS NOT NULL;

CREATE TRIGGER trg_generation_jobs_updated_at
BEFORE UPDATE ON generation_jobs
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE generation_jobs ENABLE ROW LEVEL SECURITY;

CREATE POLICY generation_jobs_tenant_isolation ON generation_jobs
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE generation_artifacts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    job_id UUID REFERENCES generation_jobs(id) ON DELETE SET NULL,
    type VARCHAR(50) NOT NULL,
    storage_key VARCHAR(512) NOT NULL,
    url TEXT NOT NULL,
    format VARCHAR(50),
    duration_ms INTEGER,
    frame_index INTEGER,
    timestamp_ms INTEGER,
    checksum_sha256 VARCHAR(64),
    status VARCHAR(50) NOT NULL DEFAULT 'ready',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT generation_artifacts_type_check CHECK (
        type IN ('text', 'audio', 'frame', 'image', 'video', 'thumbnail')
    ),
    CONSTRAINT generation_artifacts_status_check CHECK (
        status IN ('pending', 'ready', 'failed', 'archived')
    )
);

CREATE INDEX idx_generation_artifacts_tenant_job
    ON generation_artifacts (tenant_id, job_id, created_at DESC);

CREATE UNIQUE INDEX idx_generation_artifacts_storage_key
    ON generation_artifacts (tenant_id, storage_key);

ALTER TABLE generation_artifacts ENABLE ROW LEVEL SECURITY;

CREATE POLICY generation_artifacts_tenant_isolation ON generation_artifacts
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE stream_session_assets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    artifact_id UUID NOT NULL REFERENCES generation_artifacts(id) ON DELETE RESTRICT,
    role VARCHAR(50) NOT NULL,
    sort_order INTEGER NOT NULL DEFAULT 0,
    playback_config JSONB NOT NULL DEFAULT '{}'::jsonb,
    attached_by VARCHAR(255),
    attached_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    detached_at TIMESTAMP WITH TIME ZONE,
    CONSTRAINT stream_session_assets_role_check CHECK (
        role IN (
            'primary_video',
            'intro',
            'outro',
            'background',
            'overlay',
            'product_showcase',
            'audio_track',
            'thumbnail'
        )
    )
);

CREATE INDEX idx_stream_session_assets_session
    ON stream_session_assets (tenant_id, session_id, sort_order ASC)
    WHERE detached_at IS NULL;

CREATE UNIQUE INDEX idx_stream_session_assets_active_unique
    ON stream_session_assets (session_id, artifact_id)
    WHERE detached_at IS NULL;

ALTER TABLE stream_session_assets ENABLE ROW LEVEL SECURITY;

CREATE POLICY stream_session_assets_tenant_isolation ON stream_session_assets
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
