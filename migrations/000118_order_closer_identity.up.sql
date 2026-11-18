-- "Who closed" for comment closing (A8): per closing claim, the commenter's name, platform author id (Facebook ASID,
-- app-scoped), the comment's permalink, quantity and time, visible only to the shop owner/team and deleted 90 days
-- after the closing was first recorded. Owner decision 2026-11-17. Additive only: one new table; 000097 tables are
-- untouched (order_intent_claims keeps its HMAC actor_key and its 24 h purge, order_intent_results keeps no identity).
--
-- Best effort: the platform may hide the commenter. Then author_id and author_name are NULL and author_hidden is TRUE
-- (one row per comment, since a hidden commenter cannot be deduplicated), which is what the hidden rate is measured on.
--
-- Written and read only by ai-connector-service. Every statement filters by tenant_id explicitly; RLS is ENABLE (not
-- FORCE) like 000097/000117, so a tenant-scoped, non-owner role sees only rows of app.current_tenant, plus the one
-- exception below: rows past expires_at are visible to and deletable by any role, so the retention purge runs as a
-- plain bounded delete without a cross-tenant function.
-- Re-runnable: the down migration keeps the table when it has rows, so this file must apply over it.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS order_intent_closers (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    session_id UUID NOT NULL,
    code_id UUID NOT NULL REFERENCES session_order_codes(id) ON DELETE CASCADE,
    -- 'a:<author_id>' for a known commenter (one row per person per code, latest quantity wins),
    -- 's:<source_hash>' for a hidden one (one row per comment).
    closer_key VARCHAR(80) NOT NULL,
    platform VARCHAR(16) NOT NULL,
    author_id VARCHAR(64),
    author_name VARCHAR(256),
    author_hidden BOOLEAN NOT NULL,
    quantity INTEGER NOT NULL,
    comment_url VARCHAR(1024),
    closed_at TIMESTAMPTZ NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT order_intent_closers_settings_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES session_order_settings (tenant_id, session_id) ON DELETE CASCADE,
    CONSTRAINT order_intent_closers_key_unique UNIQUE (tenant_id, session_id, code_id, closer_key),
    CONSTRAINT order_intent_closers_quantity_check CHECK (quantity BETWEEN 1 AND 10),
    CONSTRAINT order_intent_closers_hidden_check CHECK (author_hidden = (author_id IS NULL)),
    CONSTRAINT order_intent_closers_author_id_check CHECK (author_id IS NULL OR author_id ~ '^[A-Za-z0-9_.-]{1,64}$'),
    CONSTRAINT order_intent_closers_url_check CHECK (comment_url IS NULL OR comment_url ~ '^https://(www\.)?facebook\.com/')
);

CREATE INDEX IF NOT EXISTS idx_order_intent_closers_session ON order_intent_closers (tenant_id, session_id, closed_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_order_intent_closers_author ON order_intent_closers (tenant_id, author_id) WHERE author_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_order_intent_closers_expires ON order_intent_closers (expires_at);

ALTER TABLE order_intent_closers ENABLE ROW LEVEL SECURITY;

-- Policies are created only when absent, so this file also applies over a table kept by the down migration.
DO $mig$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policy WHERE polrelid = 'public.order_intent_closers'::regclass
                   AND polname = 'order_intent_closers_tenant_isolation') THEN
        CREATE POLICY order_intent_closers_tenant_isolation ON order_intent_closers
            USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
            WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policy WHERE polrelid = 'public.order_intent_closers'::regclass
                   AND polname = 'order_intent_closers_expired_select') THEN
        CREATE POLICY order_intent_closers_expired_select ON order_intent_closers FOR SELECT USING (expires_at < now());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policy WHERE polrelid = 'public.order_intent_closers'::regclass
                   AND polname = 'order_intent_closers_expired_purge') THEN
        CREATE POLICY order_intent_closers_expired_purge ON order_intent_closers FOR DELETE USING (expires_at < now());
    END IF;
END $mig$;

REVOKE ALL ON order_intent_closers FROM PUBLIC;
