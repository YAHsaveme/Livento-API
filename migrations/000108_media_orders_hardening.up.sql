-- Group 2 hardening (review of 000106). Additive and re-runnable.
--  1. media_order_intents: a durable record of every credit charge attempt BEFORE the wallet is called, so a charge can never
--     exist without a trace that a sweeper can reconcile (order exists -> completed, otherwise refund -> refunded).
--     consume_key = 'media-order:<order id>:<attempt>'; a retry after a refund is a new attempt and really charges again.
--  2. media_order_files: 'deleting' claim state (atomic purge claim), the immutable copy's ETag, and a per-result delivery
--     marker so results attached during a redo stay hidden from the customer until the next delivery.
--  3. media_order_events: also guarded against TRUNCATE.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS media_order_intents (
    order_id UUID NOT NULL,
    attempt INTEGER NOT NULL CHECK (attempt >= 1),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    actor TEXT NOT NULL,
    amount INTEGER NOT NULL CHECK (amount > 0),
    consume_key TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'consumed', 'completed', 'refunding', 'refunded')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (order_id, attempt)
);
ALTER TABLE media_order_intents DROP CONSTRAINT IF EXISTS media_order_intents_state_check;
ALTER TABLE media_order_intents ADD CONSTRAINT media_order_intents_state_check
    CHECK (state IN ('pending', 'consumed', 'completed', 'refunding', 'refunded'));
DROP INDEX IF EXISTS idx_media_order_intents_open;
CREATE INDEX idx_media_order_intents_open ON media_order_intents (updated_at) WHERE state IN ('pending', 'consumed', 'refunding');

ALTER TABLE media_order_files ADD COLUMN IF NOT EXISTS etag TEXT;
ALTER TABLE media_order_files ADD COLUMN IF NOT EXISTS delivered_at TIMESTAMPTZ;
ALTER TABLE media_order_files ADD COLUMN IF NOT EXISTS deleting_since TIMESTAMPTZ;
ALTER TABLE media_order_files DROP CONSTRAINT IF EXISTS media_order_files_status_check;
ALTER TABLE media_order_files ADD CONSTRAINT media_order_files_status_check
    CHECK (status IN ('pending', 'ready', 'deleting', 'deleted'));
-- Results delivered before this migration keep working: a result counts as delivered only when it was demonstrably attached
-- at or before the order's recorded delivery (ready_at <= delivered_at). A replacement attached AFTER that delivery (a redo
-- in progress) stays hidden until the next delivery, and a rerun never touches a file that already has a marker.
UPDATE media_order_files f SET delivered_at = o.delivered_at
  FROM media_orders o WHERE o.id = f.order_id AND f.role = 'result' AND f.status IN ('ready', 'deleted')
   AND f.delivered_at IS NULL AND o.delivered_at IS NOT NULL AND f.ready_at IS NOT NULL AND f.ready_at <= o.delivered_at;
DROP INDEX IF EXISTS idx_media_order_files_orphans;
CREATE INDEX idx_media_order_files_orphans ON media_order_files (created_at) WHERE status = 'pending';

CREATE OR REPLACE FUNCTION media_order_events_no_truncate() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'media order events are append-only'; END; $$;
DROP TRIGGER IF EXISTS media_order_events_no_truncate ON media_order_events;
CREATE TRIGGER media_order_events_no_truncate BEFORE TRUNCATE ON media_order_events
    FOR EACH STATEMENT EXECUTE FUNCTION media_order_events_no_truncate();

ALTER TABLE media_order_intents ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON media_order_intents;
CREATE POLICY tenant_isolation ON media_order_intents USING (
    tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid
    OR current_setting('app.media_orders_scope', true) = 'team');

DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.payment_orders'::regclass AND a.privilege_type = 'UPDATE'
          AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON media_order_intents TO %s', r);
    END LOOP;
END $grants$;
