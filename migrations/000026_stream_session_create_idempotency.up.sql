-- Durable create-session idempotency. A client retry with the same key and
-- semantic payload returns the original session; key reuse with another
-- payload is rejected.

ALTER TABLE stream_sessions
    ADD COLUMN create_idempotency_key VARCHAR(255),
    ADD COLUMN create_request_hash CHAR(64),
    ADD CONSTRAINT stream_sessions_create_idempotency_pair_check CHECK (
        (create_idempotency_key IS NULL AND create_request_hash IS NULL)
        OR (create_idempotency_key IS NOT NULL AND create_request_hash IS NOT NULL)
    );

CREATE UNIQUE INDEX idx_stream_sessions_create_idempotency
    ON stream_sessions (tenant_id, create_idempotency_key)
    WHERE create_idempotency_key IS NOT NULL;
