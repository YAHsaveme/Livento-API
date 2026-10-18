-- M5: a durable queue for transactional (system) email: credit top-up, payment received, low and
-- exhausted credit, session ended. Additive only: a new table, no existing row or column changes.
--
-- The queue is written in the SAME transaction as the state change that caused it (the M3
-- SettlementNotifier port), so a settlement or a credit grant can never exist without its
-- notification intent. Delivery is at-least-once: a process that dies after SMTP accepted the
-- message but before the row is marked 'sent' leaves a 'sending' row whose lease lapses, and the
-- message is sent again. Callers must read the outcome, not count messages.

CREATE TABLE email_outbox (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Nullable: a system email does not have to belong to a tenant (for example an operator notice).
    tenant_id UUID REFERENCES tenants(id) ON DELETE CASCADE,
    -- Nullable and ON DELETE SET NULL: the queue row outlives neither the send nor the retention
    -- window, so a deleted user must not block (or be blocked by) the queue.
    recipient_user_id UUID REFERENCES users(id) ON DELETE SET NULL,
    to_email VARCHAR(254) NOT NULL,
    template VARCHAR(60) NOT NULL,
    locale VARCHAR(10) NOT NULL DEFAULT 'vi',
    -- Render data only. Never a secret, never an OTP, never a token: the row is durable and readable
    -- by operators. Any value rendered missing stays missing (see templates.go).
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- Event + template + recipient. A repeated event (a replayed webhook, a repeated Kafka delivery)
    -- produces the same key and therefore one row, never a second email.
    dedupe_key VARCHAR(300) NOT NULL,
    status VARCHAR(15) NOT NULL DEFAULT 'pending',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- Lease of the worker that claimed the row. A lapsed lease is reclaimed (at-least-once).
    locked_until TIMESTAMPTZ,
    -- Redacted: never the SMTP response, never the payload. Length-capped by the column.
    last_error VARCHAR(500),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    sent_at TIMESTAMPTZ,
    CONSTRAINT email_outbox_to_email_check CHECK (position('@' IN to_email) > 1),
    CONSTRAINT email_outbox_template_check CHECK (template ~ '^[a-z][a-z0-9_]{1,59}$'),
    CONSTRAINT email_outbox_payload_object_check CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT email_outbox_status_check CHECK (status IN ('pending', 'sending', 'sent', 'dead', 'cancelled')),
    CONSTRAINT email_outbox_attempts_check CHECK (attempts >= 0),
    CONSTRAINT email_outbox_dedupe_key_check CHECK (char_length(dedupe_key) BETWEEN 1 AND 300),
    -- A 'sent' row always has its timestamp, and no other status has one: the two can never disagree.
    CONSTRAINT email_outbox_sent_at_check CHECK ((status = 'sent') = (sent_at IS NOT NULL)),
    -- The lease is owned by 'sending' and nobody else. Both directions matter: a claimed row without a
    -- lease would never be swept (a NULL comparison in WHERE matches nothing), so the message would sit
    -- "in flight" forever with no error anywhere; a released row that kept its lease would be skipped by
    -- the claim scan. A CHECK turns both into a loud failure at the write that caused them.
    CONSTRAINT email_outbox_lease_check CHECK ((status = 'sending') = (locked_until IS NOT NULL)),
    CONSTRAINT email_outbox_dedupe_key_unique UNIQUE (dedupe_key)
);

-- The due scan of the worker: pending rows whose backoff has elapsed, oldest first.
CREATE INDEX idx_email_outbox_due
    ON email_outbox (next_attempt_at, created_at)
    WHERE status = 'pending';

-- The lease sweep: 'sending' rows whose worker died.
CREATE INDEX idx_email_outbox_lease
    ON email_outbox (locked_until)
    WHERE status = 'sending';

-- Retention: terminal rows past their window.
CREATE INDEX idx_email_outbox_retention
    ON email_outbox (created_at)
    WHERE status IN ('sent', 'dead', 'cancelled');

-- Data-deletion requests cancel every queue row of one recipient before anything is anonymized.
CREATE INDEX idx_email_outbox_recipient
    ON email_outbox (recipient_user_id)
    WHERE status IN ('pending', 'sending');

ALTER TABLE email_outbox ENABLE ROW LEVEL SECURITY;

-- Same convention as payment_orders (000018): ENABLE only, not FORCE. The sending worker scans
-- across tenants and production connects as the service role, which is how every other customer
-- table is already read. Isolation therefore does NOT depend on this policy: every query filters by
-- tenant_id explicitly, and the policy exists so a tenant-scoped role (the Web) sees only its own rows.
CREATE POLICY email_outbox_tenant_isolation ON email_outbox
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

REVOKE ALL ON email_outbox FROM PUBLIC;
