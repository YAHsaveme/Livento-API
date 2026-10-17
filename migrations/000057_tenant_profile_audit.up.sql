-- M2: business profile per tenant and an append-only audit trail of tenant-level changes.
-- Additive only. Both tables follow the tenant_members RLS convention (app.current_tenant); the services still
-- filter by tenant_id in every query, so isolation never depends on RLS alone.
CREATE TABLE tenant_profiles (
    tenant_id     UUID PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    legal_name    VARCHAR(200) NOT NULL DEFAULT '',
    tax_id        VARCHAR(20)  NOT NULL DEFAULT '',
    phone         VARCHAR(20)  NOT NULL DEFAULT '',
    address       VARCHAR(500) NOT NULL DEFAULT '',
    contact_email VARCHAR(254) NOT NULL DEFAULT '',
    logo_url      TEXT,
    updated_by    UUID,
    created_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at    TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);

ALTER TABLE tenant_profiles ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_profiles_tenant_isolation ON tenant_profiles
    USING (tenant_id = nullif(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.current_tenant', true), '')::uuid);

-- No FK to tenants: the trail must survive the workspace it describes.
CREATE TABLE tenant_audit_events (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      UUID NOT NULL,
    actor_user_id  UUID,
    action         VARCHAR(64) NOT NULL,
    target_type    VARCHAR(64) NOT NULL DEFAULT '',
    target_id      VARCHAR(128) NOT NULL DEFAULT '',
    changed_fields TEXT[] NOT NULL DEFAULT '{}',
    created_at     TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT tenant_audit_events_action_check CHECK (action ~ '^[a-z_]+(\.[a-z_]+)+$')
);
CREATE INDEX idx_tenant_audit_events_tenant_time ON tenant_audit_events (tenant_id, created_at DESC, id DESC);

CREATE FUNCTION tenant_audit_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'tenant_audit_events is append-only';
END; $$;
CREATE TRIGGER tenant_audit_events_no_change BEFORE UPDATE OR DELETE ON tenant_audit_events
 FOR EACH ROW EXECUTE FUNCTION tenant_audit_events_append_only();
CREATE TRIGGER tenant_audit_events_no_truncate BEFORE TRUNCATE ON tenant_audit_events
 FOR EACH STATEMENT EXECUTE FUNCTION tenant_audit_events_append_only();

ALTER TABLE tenant_audit_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_audit_events_tenant_isolation ON tenant_audit_events
    USING (tenant_id = nullif(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.current_tenant', true), '')::uuid);
