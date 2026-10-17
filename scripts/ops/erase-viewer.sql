-- Livento viewer (commenter) data erasure: one viewer id inside ONE tenant. M8.
--
-- Usage (psql, as the database OWNER login):
--   psql -X -v ON_ERROR_STOP=1 -v tenant=<tenant uuid> -v viewer=<Facebook author / user id> -v operator='<your name>' -v confirm=ERASE \
--        -f scripts/ops/erase-viewer.sql
-- Read docs/runbooks/data-deletion.md first. One transaction.
--
--   * DELETES the viewer's profile and signals, chat events and quarantined comments.
--   * REDACTS (keeps the row, because other records point at it): the viewer's comments in the comment inbox and the
--     moderation queue (author id/name -> erased, text -> '[đã xóa]'), and any AI request/response payload that
--     mentions the viewer id, in ai_requests, ai_responses and the stored webhook events (payload replaced by
--     {"redacted": true}; the match is literal, wildcard characters in the id do not widen it).
--   * Writes a `viewer.erase` event to the tenant audit trail (the viewer id is NOT stored there, only a hash prefix).

\set ON_ERROR_STOP on
\if :{?tenant}
\else
  DO $m$ BEGIN RAISE EXCEPTION 'missing -v tenant=<uuid>'; END $m$;
\endif
\if :{?viewer}
\else
  DO $m$ BEGIN RAISE EXCEPTION 'missing -v viewer=<id>'; END $m$;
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
SELECT set_config('erase.tenant', :'tenant', true), set_config('erase.viewer', :'viewer', true),
       set_config('erase.operator', :'operator', true), set_config('erase.confirm', :'confirm', true);

DO $erase$
DECLARE
  tid uuid := current_setting('erase.tenant')::uuid;
  v text := current_setting('erase.viewer');
  op text := left(current_setting('erase.operator'), 120);
  n bigint; total bigint := 0;
BEGIN
  PERFORM set_config('app.current_tenant', tid::text, true);
  IF current_setting('erase.confirm') <> 'ERASE' THEN RAISE EXCEPTION 'pass -v confirm=ERASE'; END IF;
  IF length(btrim(v)) < 3 THEN RAISE EXCEPTION 'the viewer id looks empty or too short'; END IF;
  IF NOT EXISTS (SELECT 1 FROM tenants WHERE id = tid) THEN RAISE EXCEPTION 'tenant % does not exist', tid; END IF;

  DELETE FROM viewer_product_signals WHERE tenant_id = tid AND viewer_id IN (SELECT id FROM viewer_profiles WHERE tenant_id = tid AND platform_user_id = v);
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  DELETE FROM viewer_profiles WHERE tenant_id = tid AND platform_user_id = v;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  DELETE FROM stream_chat_events WHERE tenant_id = tid AND user_id = v;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  DELETE FROM facebook_comment_quarantine WHERE tenant_id = tid AND author_id = v;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;

  UPDATE platform_comment_inbox SET author_id = 'erased', author_username = NULL, message = '[đã xóa]', normalized_text = '[đã xóa]',
         canonical_payload = '{"redacted": true}'::jsonb, metadata = '{}'::jsonb
   WHERE tenant_id = tid AND author_id = v;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE moderation_queue_items SET author_id = 'erased', author_username = NULL, content_text = '[đã xóa]', metadata = '{}'::jsonb
   WHERE tenant_id = tid AND author_id = v;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  -- position(), not LIKE: a viewer id containing % or _ must match literally and never widen the redaction
  UPDATE ai_requests SET request_payload = '{"redacted": true}'::jsonb, response_payload = '{"redacted": true}'::jsonb
   WHERE tenant_id = tid AND (position(v in request_payload::text) > 0 OR position(v in COALESCE(response_payload::text, '')) > 0);
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE ai_responses SET payload = '{"redacted": true}'::jsonb
   WHERE tenant_id = tid AND position(v in payload::text) > 0;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;
  UPDATE webhook_events SET raw_payload = '{"redacted": true}'::jsonb, signature_header = NULL
   WHERE tenant_id = tid AND position(v in raw_payload::text) > 0;
  GET DIAGNOSTICS n = ROW_COUNT; total := total + n;

  INSERT INTO tenant_audit_events (tenant_id, action, target_type, target_id, changed_fields)
  VALUES (tid, 'viewer.erase', 'viewer', left(encode(sha256(convert_to(v, 'UTF8')), 'hex'), 12), ARRAY['operator:' || op, 'rows:' || total]);
  RAISE NOTICE 'ERASED viewer data in tenant %: % rows deleted or redacted', tid, total;
END
$erase$;

COMMIT;
