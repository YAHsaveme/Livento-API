-- Internal team notes on a manual photo/video order (plan item 2.5). A separate append-only table, never joined into any
-- customer-facing read, so a note can not leak through the order views. Idempotent; the grants mirror media_order_events.
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS media_order_notes (
    id BIGSERIAL PRIMARY KEY,
    tenant_id UUID NOT NULL,
    order_id UUID NOT NULL,
    author TEXT NOT NULL CHECK (char_length(author) BETWEEN 1 AND 128),
    body TEXT NOT NULL CHECK (char_length(btrim(body)) >= 1 AND char_length(body) <= 2000),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_media_order_notes_order ON media_order_notes (order_id, id);
CREATE OR REPLACE FUNCTION media_order_notes_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'media order notes are append-only'; END; $$;
DROP TRIGGER IF EXISTS media_order_notes_no_edit ON media_order_notes;
CREATE TRIGGER media_order_notes_no_edit BEFORE UPDATE OR DELETE ON media_order_notes
    FOR EACH ROW EXECUTE FUNCTION media_order_notes_append_only();

-- Team scope only: a customer (tenant) session can never read a note, even of its own order.
ALTER TABLE media_order_notes ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS team_only ON media_order_notes;
CREATE POLICY team_only ON media_order_notes USING (current_setting('app.media_orders_scope', true) = 'team');

DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.payment_orders'::regclass AND a.privilege_type = 'UPDATE'
          AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT ON media_order_notes TO %s', r);
        EXECUTE format('GRANT USAGE ON SEQUENCE media_order_notes_id_seq TO %s', r);
    END LOOP;
END $grants$;
