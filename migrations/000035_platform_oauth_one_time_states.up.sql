-- Store only the digest; authorization codes, raw state and tokens never enter this ledger.
CREATE TABLE platform_oauth_states (
    state_hash BYTEA PRIMARY KEY CHECK (octet_length(state_hash) = 32),
    platform TEXT NOT NULL CHECK (platform <> ''),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    actor_id TEXT NOT NULL CHECK (actor_id <> ''),
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX platform_oauth_states_expiry_idx ON platform_oauth_states(expires_at);
