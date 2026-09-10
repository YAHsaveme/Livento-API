ALTER TABLE ai_runtime_sessions
    DROP CONSTRAINT IF EXISTS ai_runtime_sessions_avatar_tenant_fk,
    DROP CONSTRAINT IF EXISTS ai_runtime_sessions_config_tenant_fk,
    DROP CONSTRAINT IF EXISTS ai_runtime_sessions_host_tenant_fk,
    DROP CONSTRAINT IF EXISTS ai_runtime_sessions_stream_tenant_fk;

ALTER TABLE ai_runtime_avatars
    DROP CONSTRAINT IF EXISTS ai_runtime_avatars_config_tenant_fk,
    DROP CONSTRAINT IF EXISTS ai_runtime_avatars_host_tenant_fk;

ALTER TABLE stream_session_cast_members
    DROP CONSTRAINT IF EXISTS stream_session_cast_config_tenant_fk,
    DROP CONSTRAINT IF EXISTS stream_session_cast_host_tenant_fk,
    DROP CONSTRAINT IF EXISTS stream_session_cast_session_tenant_fk;

ALTER TABLE ai_runtime_avatars
    DROP CONSTRAINT IF EXISTS ai_runtime_avatars_tenant_id_unique;

ALTER TABLE ai_host_configs
    DROP CONSTRAINT IF EXISTS ai_host_configs_tenant_host_id_unique;

ALTER TABLE ai_hosts
    DROP CONSTRAINT IF EXISTS ai_hosts_tenant_id_unique;

ALTER TABLE stream_sessions
    DROP CONSTRAINT IF EXISTS stream_sessions_tenant_id_unique;
