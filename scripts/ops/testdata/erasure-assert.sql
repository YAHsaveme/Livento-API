-- Assertions for the erasure proof. Run after erase-viewer (viewer-A in tenant A) and then erase-tenant (tenant A).
-- Any failed expectation raises and the caller (psql ON_ERROR_STOP) fails.
DO $assert$
DECLARE
  a uuid := 'aaaaaaaa-0000-4000-8000-00000000000a';
  b uuid := 'bbbbbbbb-0000-4000-8000-00000000000b';
  n bigint;
  tbl text;
BEGIN
  -- tenant A: no row left in any non-retained tenant table, no token anywhere
  FOR tbl IN SELECT DISTINCT c.table_name FROM information_schema.columns c
      JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE' -- views are not erasable data (and show the anonymized tenant row)
      WHERE c.table_schema = 'public' AND c.column_name = 'tenant_id'
      AND c.table_name NOT IN ('tenants','billing_usage_events','billing_usage_ledger_entries','budget_cost_events','budget_decisions',
        'live_credit_evidence_intake','live_credit_health_observations','live_credit_ledger_entries','live_credit_leases','live_credit_session_meters',
        'payment_orders','customer_subscriptions','subscription_entitlement_counters','subscription_entitlement_events','platform_admin_credit_commands','tenant_audit_events') LOOP
    EXECUTE format('SELECT count(*) FROM %I WHERE tenant_id = $1', tbl) INTO n USING a;
    IF n <> 0 THEN RAISE EXCEPTION 'tenant A still has % rows in %', n, tbl; END IF;
  END LOOP;
  SELECT count(*) INTO n FROM platform_connections WHERE access_token LIKE 'SECRET-PAGE-TOKEN-A%' OR refresh_token LIKE 'SECRET-REFRESH-A%';
  IF n <> 0 THEN RAISE EXCEPTION 'a tenant A token survived'; END IF;

  -- retained records of A are still there
  SELECT count(*) INTO n FROM live_credit_ledger_entries WHERE tenant_id = a;
  IF n <> 1 THEN RAISE EXCEPTION 'the credit ledger of A must be retained, got %', n; END IF;
  SELECT count(*) INTO n FROM live_credit_session_meters WHERE tenant_id = a;
  IF n <> 1 THEN RAISE EXCEPTION 'the credit meter of A must be retained, got %', n; END IF;

  -- the tenant row and the accounts are anonymized, not deleted
  IF (SELECT name FROM tenants WHERE id = a) <> 'Đã xóa' OR (SELECT config FROM tenants WHERE id = a) <> '{}'::jsonb THEN RAISE EXCEPTION 'tenant A not anonymized'; END IF;
  IF (SELECT slug FROM tenants WHERE id = a) = 'cua-hang-a' THEN RAISE EXCEPTION 'tenant A slug kept'; END IF;
  IF EXISTS (SELECT 1 FROM users WHERE id = 'a0000000-0000-4000-8000-0000000000a1' AND (email = 'only_a@example.com' OR full_name <> '' OR is_active)) THEN
    RAISE EXCEPTION 'the A-only user was not anonymized and disabled';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM users WHERE id = 'a0000000-0000-4000-8000-0000000000a2' AND email = 'shared@example.com' AND is_active) THEN
    RAISE EXCEPTION 'the user shared with tenant B must be left alone';
  END IF;

  -- the audit trail records the erasure without the viewer id
  SELECT count(*) INTO n FROM tenant_audit_events WHERE tenant_id = a AND action = 'tenant.erase';
  IF n <> 1 THEN RAISE EXCEPTION 'one tenant.erase event expected, got %', n; END IF;
  SELECT count(*) INTO n FROM tenant_audit_events WHERE tenant_id = a AND action = 'viewer.erase' AND target_id = 'viewer-A';
  IF n <> 0 THEN RAISE EXCEPTION 'the raw viewer id must not be written to the audit trail'; END IF;

  -- support records of the erased A-only account are gone (by user id AND by the e-mail typed as a guest); the shared user's stay
  SELECT count(*) INTO n FROM support_conversations WHERE lower(email) = 'only_a@example.com' OR user_id = 'a0000000-0000-4000-8000-0000000000a1';
  IF n <> 0 THEN RAISE EXCEPTION 'support conversations of the erased account survived: %', n; END IF;
  SELECT count(*) INTO n FROM customer_inquiries WHERE lower(email) = 'only_a@example.com' OR user_id = 'a0000000-0000-4000-8000-0000000000a1';
  IF n <> 0 THEN RAISE EXCEPTION 'contact inquiries of the erased account survived: %', n; END IF;
  SELECT count(*) INTO n FROM support_messages m WHERE NOT EXISTS (SELECT 1 FROM support_conversations c WHERE c.id = m.conversation_id);
  IF n <> 0 THEN RAISE EXCEPTION 'orphan support messages: %', n; END IF;
  SELECT count(*) INTO n FROM support_conversations WHERE user_id = 'a0000000-0000-4000-8000-0000000000a2';
  IF n <> 1 THEN RAISE EXCEPTION 'the shared user support conversation must stay, got %', n; END IF;
  SELECT count(*) INTO n FROM customer_inquiries WHERE user_id = 'a0000000-0000-4000-8000-0000000000a2';
  IF n <> 1 THEN RAISE EXCEPTION 'the shared user inquiry must stay, got %', n; END IF;

  -- tenant B is completely untouched
  SELECT count(*) INTO n FROM platform_connections WHERE tenant_id = b AND access_token = 'SECRET-PAGE-TOKEN-B';
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B connection changed'; END IF;
  IF (SELECT name FROM tenants WHERE id = b) <> 'Cửa Hàng B' THEN RAISE EXCEPTION 'tenant B renamed'; END IF;
  SELECT count(*) INTO n FROM stream_sessions WHERE tenant_id = b;
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B sessions changed'; END IF;
  SELECT count(*) INTO n FROM platform_comment_inbox WHERE tenant_id = b AND author_id = 'viewer-B' AND message = 'Bình luận B';
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B comment changed'; END IF;
  SELECT count(*) INTO n FROM ai_requests WHERE tenant_id = b AND request_payload->>'author' = 'viewer-B';
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B ai request changed'; END IF;
  SELECT count(*) INTO n FROM ai_responses WHERE tenant_id = b AND payload->>'to' = 'viewer-B';
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B ai response changed'; END IF;
  SELECT count(*) INTO n FROM webhook_events WHERE tenant_id = b AND raw_payload->>'from' = 'viewer-B';
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B webhook event changed'; END IF;
  SELECT count(*) INTO n FROM viewer_profiles WHERE tenant_id = b;
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B viewer changed'; END IF;
  SELECT count(*) INTO n FROM tenant_members WHERE tenant_id = b;
  IF n <> 2 THEN RAISE EXCEPTION 'tenant B members changed'; END IF;

  -- BYOK avatar (000098): tenant A's connections (ciphertext) and private avatars are gone, tenant B's are untouched
  SELECT count(*) INTO n FROM tenant_avatar_connections WHERE tenant_id = a;
  IF n <> 0 THEN RAISE EXCEPTION 'tenant A avatar connections survived: %', n; END IF;
  SELECT count(*) INTO n FROM avatar_catalog WHERE owner_tenant_id = a;
  IF n <> 0 THEN RAISE EXCEPTION 'tenant A private avatars survived: %', n; END IF;
  SELECT count(*) INTO n FROM tenant_avatar_connections WHERE tenant_id = b AND secret_ciphertext IS NOT NULL;
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B avatar connection changed'; END IF;
  SELECT count(*) INTO n FROM avatar_catalog WHERE owner_tenant_id = b;
  IF n <> 1 THEN RAISE EXCEPTION 'tenant B private avatar changed'; END IF;
END
$assert$;
