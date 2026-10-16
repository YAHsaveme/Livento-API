-- M3: second payment provider (PayOS), order-level settlement and a frozen Live Credit grant.
-- Additive only: no column or row is removed, so a rollback of the application keeps every order.

-- 1. Provider list.
ALTER TABLE payment_orders DROP CONSTRAINT payment_orders_provider_check;
ALTER TABLE payment_orders
    ADD CONSTRAINT payment_orders_provider_check CHECK (provider IN ('momo', 'payos'));

-- 2. Credit frozen at checkout (never re-read from the plan), settlement state, reconciliation.
ALTER TABLE service_plans
    ADD COLUMN live_credit_minutes INTEGER,
    ADD CONSTRAINT service_plans_live_credit_minutes_check
        CHECK (live_credit_minutes IS NULL OR live_credit_minutes BETWEEN 1 AND 525600);

ALTER TABLE payment_orders
    ADD COLUMN credit_grant_ms BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN plan_catalog_version INTEGER,
    ADD COLUMN grant_key VARCHAR(200),
    ADD COLUMN grant_reason VARCHAR(200),
    ADD COLUMN credit_grant_status VARCHAR(12) NOT NULL DEFAULT 'none',
    ADD COLUMN credit_grant_attempts INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN credit_grant_next_at TIMESTAMPTZ,
    ADD COLUMN credit_granted_at TIMESTAMPTZ,
    ADD COLUMN settled_at TIMESTAMPTZ,
    ADD COLUMN paid_after_expiry BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN provider_payment_link_id VARCHAR(120),
    ADD COLUMN last_reconciled_at TIMESTAMPTZ,
    ADD CONSTRAINT payment_orders_credit_grant_ms_check CHECK (credit_grant_ms >= 0),
    ADD CONSTRAINT payment_orders_credit_grant_status_check
        CHECK (credit_grant_status IN ('none', 'pending', 'granted', 'failed')),
    ADD CONSTRAINT payment_orders_credit_grant_frozen_check
        CHECK (credit_grant_ms = 0 OR (grant_key IS NOT NULL AND grant_reason IS NOT NULL));

-- 3. Orders that were paid before this migration: already settled, subscription already applied,
--    and no credit is granted retroactively (they were created before the credit feature).
UPDATE payment_orders
SET settled_at = COALESCE(paid_at, updated_at),
    credit_grant_status = 'none'
WHERE status = 'paid' AND settled_at IS NULL;

-- 4. PayOS orderCode is an integer: a sequence is the single source of unique codes.
CREATE SEQUENCE payos_order_code_seq START WITH 100000000 INCREMENT BY 1 NO CYCLE;

-- 5. Append-only trail of the money-relevant steps (who/what/when), including operator retries.
CREATE TABLE payment_order_events (
    id BIGSERIAL PRIMARY KEY,
    order_id UUID NOT NULL REFERENCES payment_orders(id) ON DELETE RESTRICT,
    at TIMESTAMPTZ NOT NULL DEFAULT now(),
    actor TEXT NOT NULL CHECK (char_length(actor) BETWEEN 1 AND 100),
    event TEXT NOT NULL CHECK (event IN ('settled', 'credit_granted', 'credit_grant_parked', 'credit_grant_retry_requested')),
    detail TEXT CHECK (detail IS NULL OR char_length(detail) <= 200)
);
CREATE INDEX idx_payment_order_events_order ON payment_order_events (order_id, id);
CREATE OR REPLACE FUNCTION payment_order_events_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'payment order events are append-only'; END; $$;
CREATE TRIGGER payment_order_events_no_edit BEFORE UPDATE OR DELETE ON payment_order_events
    FOR EACH ROW EXECUTE FUNCTION payment_order_events_append_only();
CREATE TRIGGER payment_order_events_no_truncate BEFORE TRUNCATE ON payment_order_events
    FOR EACH STATEMENT EXECUTE FUNCTION payment_order_events_append_only();

-- 6. Workers.
CREATE INDEX idx_payment_orders_unsettled
    ON payment_orders (created_at)
    WHERE settled_at IS NULL AND provider = 'payos';
CREATE INDEX idx_payment_orders_credit_grant_due
    ON payment_orders (credit_grant_next_at)
    WHERE credit_grant_status IN ('pending', 'failed');
CREATE UNIQUE INDEX uq_payment_orders_grant_key
    ON payment_orders (grant_key) WHERE grant_key IS NOT NULL;
