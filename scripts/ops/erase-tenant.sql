-- Livento tenant data erasure (M8 / Meta data deletion promise).
--
-- Usage (psql, as the database OWNER login, one tenant per run):
--   psql -X -v ON_ERROR_STOP=1 -v tenant=<tenant uuid> -v operator='<your name>' -v confirm=ERASE -f scripts/ops/erase-tenant.sql
-- Read docs/runbooks/data-deletion.md first. Everything runs in ONE transaction: any problem rolls it all back.
--
-- What it does
--   * REFUSES while a session of the tenant is preparing/ready/live/paused/ending (end it first).
--   * DELETES every row of the tenant in every public table that has a tenant_id column, EXCEPT the retained records
--     listed below. The table list comes from the catalog, so a table added later is erased without editing this file;
--     deletes run in foreign-key order (children first) by retrying until no progress.
--     The workspace's private avatars (avatar_catalog.owner_tenant_id) are deleted too, and its avatar-provider connections
--     (tenant_avatar_connections, the encrypted provider keys of the BYOK avatar feature) go with the tenant_id tables.
--   * KEEPS (retained records, no direct personal data: ids, amounts, timestamps): payment and subscription records,
--     the Live Credit / billing / budget ledgers and meters, platform-admin credit commands, and the append-only
--     tenant audit trail. These are accounting/audit records the law or the system's integrity requires.
--   * ANONYMIZES the tenant row (name, slug, config) and every user that belonged to no other tenant (email, name,
--     password, Google id; the account is disabled, so no token can be issued again), and DELETES those users' support
--     conversations and contact inquiries (tables without tenant_id, matched by user id or by their e-mail).
--   * WRITES one `tenant.erase` event to the tenant audit trail (operator, time, confirmation code).
--   * Fails (and rolls back) if any row of a non-retained table is still there at the end.
--
-- It cannot reach: Redis refresh tokens (they stop working because the account is disabled and expire by themselves),
-- files in object storage, and data held by providers (LemonSlice agent, TTS voice, LiveKit). See the runbook.

\set ON_ERROR_STOP on
\if :{?tenant}
\else
  DO $m$ BEGIN RAISE EXCEPTION 'missing -v tenant=<uuid>'; END $m$;
\endif
\if :{?operator}
\else
  DO $m$ BEGIN RAISE EXCEPTION 'missing -v operator=<your name>'; END $m$;
\endif
\if :{?confirm}
\else
  DO $m$ BEGIN RAISE EXCEPTION 'missing -v confirm=ERASE'; END $m$;
\endif

BEGIN;
SELECT set_config('erase.tenant', :'tenant', true), set_config('erase.operator', :'operator', true), set_config('erase.confirm', :'confirm', true);

DO $erase$
DECLARE
  tid uuid := current_setting('erase.tenant')::uuid;
  op text := left(current_setting('erase.operator'), 120);
  retained text[] := ARRAY[
    -- accounting and audit records (append-only or money): kept, they hold no direct personal data
    'billing_usage_events', 'billing_usage_ledger_entries', 'budget_cost_events', 'budget_decisions',
    'live_credit_evidence_intake', 'live_credit_health_observations', 'live_credit_ledger_entries',
    'live_credit_leases', 'live_credit_session_meters',
    'payment_orders', 'customer_subscriptions', 'subscription_entitlement_counters', 'subscription_entitlement_events',
    'platform_admin_credit_commands', 'tenant_audit_events'
  ];
  rec record;
  pending text[];
  progress boolean;
  n bigint;
  pass int := 0;
  removed bigint;
  left_rows text := '';
  code text := encode(gen_random_bytes(6), 'hex');
  avatars_done boolean := false;
BEGIN
  PERFORM set_config('app.current_tenant', tid::text, true); -- row security, in case a table FORCEs it
  IF current_setting('erase.confirm') <> 'ERASE' THEN
    RAISE EXCEPTION 'pass -v confirm=ERASE to confirm';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM tenants WHERE id = tid) THEN
    RAISE EXCEPTION 'tenant % does not exist', tid;
  END IF;
  IF EXISTS (SELECT 1 FROM tenants WHERE id = tid AND name = 'Đã xóa') THEN
    RAISE EXCEPTION 'tenant % was already erased', tid;
  END IF;
  IF EXISTS (SELECT 1 FROM stream_sessions WHERE tenant_id = tid AND status IN ('preparing','ready','live','paused','ending')) THEN
    RAISE EXCEPTION 'tenant % has a session in progress: end it first', tid;
  END IF;

  -- users that belong to this tenant ONLY (they are anonymized after the memberships are gone)
  CREATE TEMP TABLE erase_users ON COMMIT DROP AS
    SELECT m.user_id, lower(u.email) AS email FROM tenant_members m JOIN users u ON u.id = m.user_id
     WHERE m.tenant_id = tid
       AND NOT EXISTS (SELECT 1 FROM tenant_members o WHERE o.user_id = m.user_id AND o.tenant_id <> tid);

  SELECT array_agg(DISTINCT c.table_name::text) INTO pending
    FROM information_schema.columns c
    JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
   WHERE c.table_schema = 'public' AND c.column_name = 'tenant_id'
     AND c.table_name <> ALL (retained) AND c.table_name <> 'tenants';

  -- delete children before parents: retry the tables that still hit a foreign key until a pass makes no progress
  LOOP
    pass := pass + 1;
    progress := false;
    FOR rec IN SELECT unnest(pending) AS tbl LOOP
      BEGIN
        EXECUTE format('DELETE FROM %I WHERE tenant_id = $1', rec.tbl) USING tid;
        GET DIAGNOSTICS removed = ROW_COUNT;
        pending := array_remove(pending, rec.tbl);
        progress := true;
        IF removed > 0 THEN RAISE NOTICE 'erased % rows of %', removed, rec.tbl; END IF;
      EXCEPTION WHEN foreign_key_violation OR restrict_violation THEN
        NULL; -- a child table still references it: try again after the others
      END;
    END LOOP;
    -- the workspace's private avatars (owner_tenant_id, not tenant_id) are erased in the same retry: a host configuration pins them (RESTRICT)
    -- and a BYOK avatar references its connection, so they go after the host configs and before the connections.
    IF NOT avatars_done THEN
      BEGIN
        DELETE FROM avatar_catalog WHERE owner_tenant_id = tid;
        GET DIAGNOSTICS removed = ROW_COUNT;
        avatars_done := true;
        progress := true;
        IF removed > 0 THEN RAISE NOTICE 'erased % rows of avatar_catalog (private avatars)', removed; END IF;
      EXCEPTION WHEN foreign_key_violation OR restrict_violation THEN
        NULL;
      END;
    END IF;
    EXIT WHEN ((pending IS NULL OR cardinality(pending) = 0) AND avatars_done) OR NOT progress OR pass > 20;
  END LOOP;
  IF (pending IS NOT NULL AND cardinality(pending) > 0) OR NOT avatars_done THEN
    RAISE EXCEPTION 'could not erase (foreign keys from retained records?): % (private avatars done: %)', pending, avatars_done;
  END IF;

  -- support records of those accounts live in tables WITHOUT a tenant_id (keyed by user id or by the e-mail the person typed):
  -- delete them, messages included (support_messages cascade from support_conversations)
  DELETE FROM support_conversations WHERE user_id IN (SELECT user_id FROM erase_users) OR lower(email) IN (SELECT email FROM erase_users);
  GET DIAGNOSTICS n = ROW_COUNT;
  IF n > 0 THEN RAISE NOTICE 'erased % support conversations', n; END IF;
  DELETE FROM customer_inquiries WHERE user_id IN (SELECT user_id FROM erase_users) OR lower(email) IN (SELECT email FROM erase_users);
  GET DIAGNOSTICS n = ROW_COUNT;
  IF n > 0 THEN RAISE NOTICE 'erased % contact inquiries', n; END IF;

  -- anonymize accounts that belonged to this tenant only, then the tenant row itself
  UPDATE users SET email = 'deleted-' || id::text || '@deleted.invalid', full_name = '', google_id = NULL,
         password_hash = 'erased', is_active = false
   WHERE id IN (SELECT user_id FROM erase_users);
  UPDATE tenants SET name = 'Đã xóa', slug = 'deleted-' || left(id::text, 8), config = '{}'::jsonb WHERE id = tid;

  -- final check: nothing of a non-retained table may remain
  FOR rec IN
    SELECT DISTINCT c.table_name::text AS tbl
      FROM information_schema.columns c
      JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
     WHERE c.table_schema = 'public' AND c.column_name = 'tenant_id' AND c.table_name <> ALL (retained) AND c.table_name <> 'tenants'
  LOOP
    EXECUTE format('SELECT count(*) FROM %I WHERE tenant_id = $1', rec.tbl) INTO n USING tid;
    IF n > 0 THEN left_rows := left_rows || rec.tbl || '=' || n || ' '; END IF;
  END LOOP;
  IF left_rows <> '' THEN
    RAISE EXCEPTION 'rows remain after erasure: %', left_rows;
  END IF;

  INSERT INTO tenant_audit_events (tenant_id, action, target_type, target_id, changed_fields)
  VALUES (tid, 'tenant.erase', 'tenant', code, ARRAY['operator:' || op]);
  RAISE NOTICE 'ERASED tenant % ; confirmation code % ; anonymized users: %', tid, code, (SELECT count(*) FROM erase_users);
END
$erase$;

COMMIT;
