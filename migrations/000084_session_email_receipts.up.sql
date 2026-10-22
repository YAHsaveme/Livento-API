-- Durable id-only delivery intent survives email payload retention.
CREATE TABLE IF NOT EXISTS session_email_receipts (
 tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 session_id uuid NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
 recipient_user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 recorded_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(tenant_id,session_id,recipient_user_id)
);
