-- Platform administrator avatar management (design AVATAR_ADMIN_DESIGN v2). Additive: one append-only history table, guard
-- triggers on avatar_catalog, one restricted group role and two audit routes. Existing rows and readers are unchanged.
SET LOCAL lock_timeout = '5s';

-- Every successful write is recorded here together with the Idempotency-Key, the request hash and the exact answer, so a
-- retry with the same key returns the original answer without writing again.
CREATE TABLE IF NOT EXISTS avatar_catalog_history (
    id BIGSERIAL PRIMARY KEY,
    avatar_id UUID NOT NULL REFERENCES avatar_catalog(id) ON DELETE RESTRICT,
    operator TEXT NOT NULL CHECK (char_length(operator) BETWEEN 1 AND 100),
    action TEXT NOT NULL CHECK (action IN ('create', 'update', 'status')),
    idempotency_key UUID NOT NULL,
    request_hash TEXT NOT NULL CHECK (char_length(request_hash) = 64),
    before JSONB,
    after JSONB NOT NULL,
    result_status SMALLINT NOT NULL CHECK (result_status BETWEEN 200 AND 299),
    result JSONB NOT NULL,
    reason TEXT NOT NULL CHECK (char_length(reason) BETWEEN 3 AND 64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT avatar_catalog_history_key_unique UNIQUE (idempotency_key),
    CONSTRAINT avatar_catalog_history_before_check CHECK ((action = 'create') = (before IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_avatar_catalog_history_avatar ON avatar_catalog_history (avatar_id, id DESC);

CREATE OR REPLACE FUNCTION avatar_catalog_history_append_only() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'avatar catalog history is append-only'; END; $$;
REVOKE ALL ON FUNCTION avatar_catalog_history_append_only() FROM PUBLIC;
DROP TRIGGER IF EXISTS avatar_catalog_history_no_edit ON public.avatar_catalog_history;
CREATE TRIGGER avatar_catalog_history_no_edit BEFORE UPDATE OR DELETE ON avatar_catalog_history
    FOR EACH ROW EXECUTE FUNCTION avatar_catalog_history_append_only();
DROP TRIGGER IF EXISTS avatar_catalog_history_no_truncate ON public.avatar_catalog_history;
CREATE TRIGGER avatar_catalog_history_no_truncate BEFORE TRUNCATE ON avatar_catalog_history
    FOR EACH STATEMENT EXECUTE FUNCTION avatar_catalog_history_append_only();

-- Guard on avatar_catalog.
--  * slug, owner_tenant_id, id and created_at never change (unconditional).
--  * provider_ref and kind never change once ANY ai_host_configs or stream_session_cast_members row points at the avatar:
--    the Runtime reads them live, so a change would silently swap the avatar of every saved session.
-- The function is SECURITY DEFINER because the restricted admin role cannot read the two referencing tables (RLS). It is owned
-- by the migrator, which must own both tables without FORCE ROW LEVEL SECURITY (checked below, so the owner bypasses their
-- policies; a superuser migrator bypasses them as well), runs with a pinned search_path, names every table with its schema, and nobody may EXECUTE it (a trigger needs no
-- EXECUTE). The avatar row is locked FOR UPDATE first: a concurrent insert of a referencing row holds FOR KEY SHARE on it, so
-- either that insert is visible to the check or it waits until this change commits.
DO $guard$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_class c WHERE c.oid IN ('public.ai_host_configs'::regclass, 'public.stream_session_cast_members'::regclass)
               AND (c.relforcerowsecurity OR NOT EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = current_user AND (r.oid = c.relowner OR r.rolsuper OR r.rolbypassrls)))) THEN
        RAISE EXCEPTION 'the migrator must own (or bypass RLS on) ai_host_configs and stream_session_cast_members, without FORCE ROW LEVEL SECURITY';
    END IF;
END $guard$;

CREATE OR REPLACE FUNCTION avatar_catalog_guard_update() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id OR NEW.slug IS DISTINCT FROM OLD.slug
       OR NEW.owner_tenant_id IS DISTINCT FROM OLD.owner_tenant_id OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
        RAISE EXCEPTION 'avatar slug and owner are immutable' USING ERRCODE = 'AV002';
    END IF;
    IF NEW.provider_ref IS DISTINCT FROM OLD.provider_ref OR NEW.kind IS DISTINCT FROM OLD.kind THEN
        PERFORM 1 FROM public.avatar_catalog WHERE id = OLD.id FOR UPDATE;
        IF EXISTS (SELECT 1 FROM public.ai_host_configs WHERE avatar_catalog_id = OLD.id)
           OR EXISTS (SELECT 1 FROM public.stream_session_cast_members WHERE avatar_catalog_id = OLD.id) THEN
            RAISE EXCEPTION 'a referenced avatar keeps its provider reference and kind' USING ERRCODE = 'AV001';
        END IF;
    END IF;
    RETURN NEW;
END; $$;
REVOKE ALL ON FUNCTION avatar_catalog_guard_update() FROM PUBLIC;
DROP TRIGGER IF EXISTS avatar_catalog_guard_update ON public.avatar_catalog;
CREATE TRIGGER avatar_catalog_guard_update BEFORE UPDATE ON avatar_catalog
    FOR EACH ROW EXECUTE FUNCTION avatar_catalog_guard_update();

-- This is the database write boundary for the last-active rule. The API takes the same advisory lock, but direct SQL
-- through the restricted role can update status too. A statement-level trigger with transition tables evaluates the
-- final state, so a multi-row UPDATE cannot retire every active platform avatar at once.
CREATE OR REPLACE FUNCTION avatar_catalog_guard_last_active() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM old_rows old_row
        JOIN new_rows new_row USING (id)
        WHERE old_row.owner_tenant_id IS NULL
          AND old_row.status = 'active'
          AND new_row.status IS DISTINCT FROM 'active'
    ) THEN
        -- An advisory lock does not refresh a REPEATABLE READ or SERIALIZABLE snapshot. Refuse the status
        -- transition rather than let the final-state query make a decision from a stale snapshot.
        IF current_setting('transaction_isolation') <> 'read committed' THEN
            RAISE EXCEPTION 'avatar status changes require READ COMMITTED' USING ERRCODE = 'AV004';
        END IF;
        PERFORM pg_advisory_xact_lock(4708022290591403083); -- avatarCatalogLockKey, "AVATARLK"
        IF NOT EXISTS (SELECT 1 FROM public.avatar_catalog WHERE owner_tenant_id IS NULL AND status = 'active') THEN
            RAISE EXCEPTION 'the last active platform avatar cannot be hidden or retired' USING ERRCODE = 'AV003';
        END IF;
    END IF;
    RETURN NULL;
END; $$;
REVOKE ALL ON FUNCTION avatar_catalog_guard_last_active() FROM PUBLIC;
DROP TRIGGER IF EXISTS avatar_catalog_guard_last_active ON public.avatar_catalog;
CREATE TRIGGER avatar_catalog_guard_last_active AFTER UPDATE ON avatar_catalog
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
    FOR EACH STATEMENT EXECUTE FUNCTION avatar_catalog_guard_last_active();

-- No hard delete of a platform avatar. A private avatar (owner_tenant_id set, later flow) still goes with its tenant (ON DELETE
-- CASCADE) so workspace erasure keeps working. Honest limit: the table owner or a superuser can drop these triggers by DDL.
CREATE OR REPLACE FUNCTION avatar_catalog_no_delete() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'TRUNCATE' THEN
        RAISE EXCEPTION 'avatar_catalog is never truncated';
    END IF;
    IF OLD.owner_tenant_id IS NULL THEN
        RAISE EXCEPTION 'platform avatars are never hard deleted; retire them instead';
    END IF;
    RETURN OLD;
END; $$;
REVOKE ALL ON FUNCTION avatar_catalog_no_delete() FROM PUBLIC;
DROP TRIGGER IF EXISTS avatar_catalog_no_delete ON public.avatar_catalog;
CREATE TRIGGER avatar_catalog_no_delete BEFORE DELETE ON avatar_catalog
    FOR EACH ROW EXECUTE FUNCTION avatar_catalog_no_delete();
DROP TRIGGER IF EXISTS avatar_catalog_no_truncate ON public.avatar_catalog;
CREATE TRIGGER avatar_catalog_no_truncate BEFORE TRUNCATE ON avatar_catalog
    FOR EACH STATEMENT EXECUTE FUNCTION avatar_catalog_no_delete();

REVOKE ALL ON TABLE avatar_catalog_history FROM PUBLIC;
REVOKE ALL ON SEQUENCE avatar_catalog_history_id_seq FROM PUBLIC;

-- Group role (same convention as the settings and commands roles): an operator creates a LOGIN role that is its only member.
DO $roles$
DECLARE avatar_role text := 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = avatar_role) THEN
        EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', avatar_role);
    END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', avatar_role);
    EXECUTE format('GRANT SELECT ON avatar_catalog TO %I', avatar_role);
    -- Column grants: no id, owner_tenant_id, created_at or updated_at; slug only at creation.
    EXECUTE format('GRANT INSERT (slug, display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code) ON avatar_catalog TO %I', avatar_role);
    EXECUTE format('GRANT UPDATE (display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code) ON avatar_catalog TO %I', avatar_role);
    EXECUTE format('GRANT SELECT, INSERT ON avatar_catalog_history TO %I', avatar_role);
    EXECUTE format('GRANT USAGE ON SEQUENCE avatar_catalog_history_id_seq TO %I', avatar_role);
    EXECUTE format('GRANT SELECT (code) ON service_plans TO %I', avatar_role);
END $roles$;

-- avatar_catalog has no grants to any other non-owner role in migrations 000079..000081 (and the services use the
-- owning application role). RLS therefore scopes only this restricted group to platform rows without changing readers:
-- owners and superusers bypass because this is ENABLE RLS, not FORCE RLS. If a future non-owner reader is granted
-- SELECT, it needs its own explicit permissive policy before that grant is deployed.
ALTER TABLE public.avatar_catalog ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS avatar_catalog_platform_admin_select ON public.avatar_catalog;
DROP POLICY IF EXISTS avatar_catalog_platform_admin_insert ON public.avatar_catalog;
DROP POLICY IF EXISTS avatar_catalog_platform_admin_update ON public.avatar_catalog;
DO $rls$
DECLARE avatar_role text := 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_select ON public.avatar_catalog FOR SELECT TO %I USING (owner_tenant_id IS NULL)', avatar_role);
    EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_insert ON public.avatar_catalog FOR INSERT TO %I WITH CHECK (owner_tenant_id IS NULL)', avatar_role);
    EXECUTE format('CREATE POLICY avatar_catalog_platform_admin_update ON public.avatar_catalog FOR UPDATE TO %I USING (owner_tenant_id IS NULL) WITH CHECK (owner_tenant_id IS NULL)', avatar_role);
END $rls$;

-- Access log of the new routes: the 000081 list plus 'avatars' (reads) and 'avatar-commands' (writes).
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','unknown'));
