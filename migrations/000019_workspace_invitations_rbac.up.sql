CREATE UNIQUE INDEX IF NOT EXISTS uq_tenant_single_owner
    ON tenant_members (tenant_id)
    WHERE role = 'owner';

CREATE TABLE tenant_invitations (
    id UUID PRIMARY KEY,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    email VARCHAR(254) NOT NULL,
    role VARCHAR(50) NOT NULL,
    token_hash BYTEA NOT NULL UNIQUE,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    invited_by UUID NOT NULL REFERENCES users(id),
    accepted_by UUID REFERENCES users(id),
    expires_at TIMESTAMPTZ NOT NULL,
    accepted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT tenant_invitations_role_check CHECK (role IN ('admin', 'member')),
    CONSTRAINT tenant_invitations_status_check CHECK (status IN ('pending', 'accepted', 'revoked', 'expired')),
    CONSTRAINT tenant_invitations_email_normalized CHECK (email = lower(email))
);

CREATE UNIQUE INDEX uq_tenant_pending_invitation_email
    ON tenant_invitations (tenant_id, email)
    WHERE status = 'pending';

CREATE INDEX idx_tenant_invitations_tenant_status
    ON tenant_invitations (tenant_id, status, created_at DESC);

CREATE INDEX idx_tenant_invitations_expires_at
    ON tenant_invitations (expires_at)
    WHERE status = 'pending';

ALTER TABLE tenant_invitations ENABLE ROW LEVEL SECURITY;

CREATE POLICY tenant_invitations_tenant_isolation ON tenant_invitations
    USING (tenant_id = nullif(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.current_tenant', true), '')::uuid);
