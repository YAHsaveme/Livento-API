-- Group 2: manually produced photo/video orders. A customer files an order (form + product photos) and is charged credit
-- from the credit wallet (000100) at submit; the team picks it up, uploads the results and delivers. Files live in S3
-- (object keys here, bytes never in the database). Additive only: four new tables, nothing existing is changed.
--
-- Written and read by customer-service. Customer routes set app.current_tenant; the team routes and the retention sweeper
-- set app.media_orders_scope = 'team' (cross-tenant). RLS is ENABLE (not FORCE) like 000015/000097: an owner login bypasses
-- it, a tenant-scoped non-owner role sees only its own rows. Re-runnable: the down migration keeps tables that hold orders.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS media_orders (
    id UUID PRIMARY KEY,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    created_by UUID NOT NULL REFERENCES users(id),
    order_type TEXT NOT NULL CHECK (order_type IN ('photo', 'video')),
    quantity INTEGER NOT NULL CHECK (quantity BETWEEN 1 AND 50),
    -- Frozen at submit (photo 5, video 49 per unit): a later price change never alters an order.
    credit_amount INTEGER NOT NULL CHECK (credit_amount > 0),
    form JSONB NOT NULL CHECK (jsonb_typeof(form) = 'object'),
    status TEXT NOT NULL DEFAULT 'new' CHECK (status IN
        ('new', 'in_progress', 'needs_info', 'delivered', 'redo_in_progress', 'refunded', 'cancelled')),
    idempotency_key TEXT NOT NULL CHECK (char_length(idempotency_key) BETWEEN 8 AND 128),
    request_hash TEXT NOT NULL,
    -- Wallet keys: consume 'media-order:<id>', refund 'media-order-refund:<id>' (the wallet makes both idempotent).
    consume_key TEXT NOT NULL,
    assignee UUID,
    claimed_at TIMESTAMPTZ,
    info_request TEXT CHECK (info_request IS NULL OR char_length(info_request) <= 2000),
    delivery_note TEXT CHECK (delivery_note IS NULL OR char_length(delivery_note) <= 2000),
    delivered_at TIMESTAMPTZ,
    -- Files are deleted from S3 at this time (set on delivery, cancel and refund); NULL while work is open.
    purge_after TIMESTAMPTZ,
    files_purged_at TIMESTAMPTZ,
    -- Cancel and refund mark the state first and return the credit after; 'pending' is retried by the sweeper.
    refund_state TEXT CHECK (refund_state IN ('pending', 'done')),
    refund_reason TEXT CHECK (refund_reason IS NULL OR char_length(refund_reason) BETWEEN 1 AND 500),
    version INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT media_orders_idempotency_unique UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT media_orders_refund_status_check CHECK ((refund_state IS NOT NULL) = (status IN ('refunded', 'cancelled')))
);
CREATE INDEX IF NOT EXISTS idx_media_orders_queue ON media_orders (status, created_at, id);
CREATE INDEX IF NOT EXISTS idx_media_orders_tenant ON media_orders (tenant_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_media_orders_purge ON media_orders (purge_after)
    WHERE purge_after IS NOT NULL AND files_purged_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_media_orders_refund_pending ON media_orders (updated_at) WHERE refund_state = 'pending';

CREATE TABLE IF NOT EXISTS media_order_files (
    id UUID PRIMARY KEY,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    -- NULL until an uploaded customer file is attached to a submitted order.
    order_id UUID REFERENCES media_orders(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('input', 'result')),
    object_key TEXT NOT NULL UNIQUE,
    file_name TEXT NOT NULL CHECK (char_length(file_name) BETWEEN 1 AND 200),
    content_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL CHECK (size_bytes > 0),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'deleted')),
    uploaded_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    ready_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    CONSTRAINT media_order_files_result_order_check CHECK (role = 'input' OR order_id IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_media_order_files_order ON media_order_files (order_id) WHERE order_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_media_order_files_orphans ON media_order_files (created_at)
    WHERE order_id IS NULL AND status = 'pending';

-- One objective-error fix request per order (the unique order_id is the "one" rule).
CREATE TABLE IF NOT EXISTS media_order_fix_requests (
    id UUID PRIMARY KEY,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    order_id UUID NOT NULL UNIQUE REFERENCES media_orders(id) ON DELETE CASCADE,
    reason TEXT NOT NULL CHECK (reason IN
        ('product_shape_or_color', 'text_logo_wrong', 'image_defect', 'not_per_form', 'file_broken')),
    file_ids UUID[] NOT NULL DEFAULT '{}',
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 2000),
    status TEXT NOT NULL DEFAULT 'requested' CHECK (status IN ('requested', 'accepted', 'rejected')),
    decision_reason TEXT CHECK (decision_reason IS NULL OR char_length(decision_reason) BETWEEN 1 AND 1000),
    decided_by UUID,
    decided_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT media_order_fix_decision_check CHECK ((status = 'requested') = (decided_at IS NULL)
        AND (status <> 'rejected' OR decision_reason IS NOT NULL))
);

-- Append-only history. No foreign keys, so nothing cascades into the trigger and the trail survives a purge.
CREATE TABLE IF NOT EXISTS media_order_events (
    id BIGSERIAL PRIMARY KEY,
    tenant_id UUID NOT NULL,
    order_id UUID NOT NULL,
    event_type TEXT NOT NULL CHECK (char_length(event_type) BETWEEN 1 AND 40),
    actor_kind TEXT NOT NULL CHECK (actor_kind IN ('customer', 'operator', 'system')),
    actor_id TEXT NOT NULL,
    detail JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(detail) = 'object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_media_order_events_order ON media_order_events (order_id, id);
CREATE OR REPLACE FUNCTION media_order_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'media order events are append-only'; END; $$;
DROP TRIGGER IF EXISTS media_order_events_no_edit ON media_order_events;
CREATE TRIGGER media_order_events_no_edit BEFORE UPDATE OR DELETE ON media_order_events
    FOR EACH ROW EXECUTE FUNCTION media_order_events_append_only();

DO $rls$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['media_orders', 'media_order_files', 'media_order_fix_requests', 'media_order_events'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %I', t);
        EXECUTE format($p$CREATE POLICY tenant_isolation ON %I USING (
            tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid
            OR current_setting('app.media_orders_scope', true) = 'team')$p$, t);
    END LOOP;
END $rls$;

-- Privileges: migrations do not know the customer-service login, so mirror payment_orders (every non-owner role that can
-- UPDATE it gets the same access). Without such a role (owner-shaped deployment) nothing is granted.
DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.payment_orders'::regclass AND a.privilege_type = 'UPDATE'
          AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON media_orders, media_order_files, media_order_fix_requests TO %s', r);
        EXECUTE format('GRANT SELECT, INSERT ON media_order_events TO %s', r);
        EXECUTE format('GRANT USAGE ON SEQUENCE media_order_events_id_seq TO %s', r);
    END LOOP;
END $grants$;
