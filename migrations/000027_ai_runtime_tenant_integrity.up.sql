-- Enforce tenant ownership at the database boundary for canonical cast and
-- AI runtime mappings. UUID primary keys are globally unique, but composite
-- foreign keys also prove that every related row belongs to the same tenant.

ALTER TABLE stream_sessions
    ADD CONSTRAINT stream_sessions_tenant_id_unique UNIQUE (tenant_id, id);

ALTER TABLE ai_hosts
    ADD CONSTRAINT ai_hosts_tenant_id_unique UNIQUE (tenant_id, id);

ALTER TABLE ai_host_configs
    ADD CONSTRAINT ai_host_configs_tenant_host_id_unique
        UNIQUE (tenant_id, ai_host_id, id);

ALTER TABLE ai_runtime_avatars
    ADD CONSTRAINT ai_runtime_avatars_tenant_id_unique UNIQUE (tenant_id, id);

ALTER TABLE stream_session_cast_members
    ADD CONSTRAINT stream_session_cast_session_tenant_fk
        FOREIGN KEY (tenant_id, stream_session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT stream_session_cast_host_tenant_fk
        FOREIGN KEY (tenant_id, ai_host_id)
        REFERENCES ai_hosts (tenant_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT stream_session_cast_config_tenant_fk
        FOREIGN KEY (tenant_id, ai_host_id, ai_host_config_id)
        REFERENCES ai_host_configs (tenant_id, ai_host_id, id) ON DELETE RESTRICT;

ALTER TABLE ai_runtime_avatars
    ADD CONSTRAINT ai_runtime_avatars_host_tenant_fk
        FOREIGN KEY (tenant_id, ai_host_id)
        REFERENCES ai_hosts (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT ai_runtime_avatars_config_tenant_fk
        FOREIGN KEY (tenant_id, ai_host_id, ai_host_config_id)
        REFERENCES ai_host_configs (tenant_id, ai_host_id, id);

ALTER TABLE ai_runtime_sessions
    ADD CONSTRAINT ai_runtime_sessions_stream_tenant_fk
        FOREIGN KEY (tenant_id, stream_session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT ai_runtime_sessions_host_tenant_fk
        FOREIGN KEY (tenant_id, ai_host_id)
        REFERENCES ai_hosts (tenant_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT ai_runtime_sessions_config_tenant_fk
        FOREIGN KEY (tenant_id, ai_host_id, ai_host_config_id)
        REFERENCES ai_host_configs (tenant_id, ai_host_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT ai_runtime_sessions_avatar_tenant_fk
        FOREIGN KEY (tenant_id, runtime_avatar_mapping_id)
        REFERENCES ai_runtime_avatars (tenant_id, id);
