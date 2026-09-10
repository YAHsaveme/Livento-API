-- Stream session schema: livestream lifecycle, scheduling and status audit.

CREATE TABLE stream_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE RESTRICT,
    ai_host_config_id UUID NOT NULL REFERENCES ai_host_configs(id) ON DELETE RESTRICT,
    title VARCHAR(255) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    platform VARCHAR(50) NOT NULL DEFAULT 'tiktok',
    platform_account_id VARCHAR(255) NOT NULL,
    external_session_id VARCHAR(255),
    status VARCHAR(50) NOT NULL DEFAULT 'scheduled',
    auto_start BOOLEAN NOT NULL DEFAULT TRUE,
    priority INTEGER NOT NULL DEFAULT 0,
    scheduled_start_at TIMESTAMP WITH TIME ZONE NOT NULL,
    scheduled_end_at TIMESTAMP WITH TIME ZONE,
    actual_start_at TIMESTAMP WITH TIME ZONE,
    actual_end_at TIMESTAMP WITH TIME ZONE,
    failure_reason TEXT,
    cancellation_reason TEXT,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by VARCHAR(255),
    updated_by VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT stream_sessions_platform_check CHECK (platform IN ('tiktok')),
    CONSTRAINT stream_sessions_status_check CHECK (
        status IN (
            'draft',
            'scheduled',
            'preparing',
            'ready',
            'live',
            'paused',
            'ending',
            'ended',
            'canceled',
            'failed'
        )
    ),
    CONSTRAINT stream_sessions_schedule_window_check CHECK (
        scheduled_end_at IS NULL OR scheduled_end_at > scheduled_start_at
    ),
    CONSTRAINT stream_sessions_actual_window_check CHECK (
        actual_end_at IS NULL OR actual_start_at IS NULL OR actual_end_at >= actual_start_at
    )
);

CREATE INDEX idx_stream_sessions_tenant_status
    ON stream_sessions (tenant_id, status, scheduled_start_at);

CREATE INDEX idx_stream_sessions_scheduler_due
    ON stream_sessions (scheduled_start_at, priority DESC)
    WHERE status = 'scheduled' AND auto_start = TRUE;

CREATE INDEX idx_stream_sessions_auto_end
    ON stream_sessions (scheduled_end_at)
    WHERE status IN ('live', 'paused') AND scheduled_end_at IS NOT NULL;

CREATE INDEX idx_stream_sessions_ai_host
    ON stream_sessions (ai_host_id, scheduled_start_at DESC);

CREATE UNIQUE INDEX idx_stream_sessions_external_unique
    ON stream_sessions (tenant_id, platform, external_session_id)
    WHERE external_session_id IS NOT NULL;

CREATE TRIGGER trg_stream_sessions_updated_at
BEFORE UPDATE ON stream_sessions
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE stream_sessions ENABLE ROW LEVEL SECURITY;

CREATE POLICY stream_sessions_tenant_isolation ON stream_sessions
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE stream_session_status_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    from_status VARCHAR(50),
    to_status VARCHAR(50) NOT NULL,
    reason TEXT,
    actor_id VARCHAR(255),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT stream_session_status_events_from_check CHECK (
        from_status IS NULL OR from_status IN (
            'draft',
            'scheduled',
            'preparing',
            'ready',
            'live',
            'paused',
            'ending',
            'ended',
            'canceled',
            'failed'
        )
    ),
    CONSTRAINT stream_session_status_events_to_check CHECK (
        to_status IN (
            'draft',
            'scheduled',
            'preparing',
            'ready',
            'live',
            'paused',
            'ending',
            'ended',
            'canceled',
            'failed'
        )
    )
);

CREATE INDEX idx_stream_session_status_events_session
    ON stream_session_status_events (tenant_id, session_id, occurred_at ASC);

ALTER TABLE stream_session_status_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY stream_session_status_events_tenant_isolation ON stream_session_status_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
