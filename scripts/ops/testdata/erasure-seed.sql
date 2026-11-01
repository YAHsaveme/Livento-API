-- FAKE data for the erasure proof (never run against a real database).
-- Tenant A (to be erased) and tenant B (must stay untouched). User `shared` belongs to BOTH, `only_a` to A only.
BEGIN;
INSERT INTO users (id, email, password_hash, full_name) VALUES
  ('a0000000-0000-4000-8000-0000000000a1', 'only_a@example.com', 'x', 'Người Dùng A'),
  ('a0000000-0000-4000-8000-0000000000a2', 'shared@example.com', 'x', 'Người Chung'),
  ('b0000000-0000-4000-8000-0000000000b1', 'only_b@example.com', 'x', 'Người Dùng B');
INSERT INTO tenants (id, name, slug, created_by, config) VALUES
  ('aaaaaaaa-0000-4000-8000-00000000000a', 'Cửa Hàng A', 'cua-hang-a', 'a0000000-0000-4000-8000-0000000000a1', '{"k":"v"}'),
  ('bbbbbbbb-0000-4000-8000-00000000000b', 'Cửa Hàng B', 'cua-hang-b', 'b0000000-0000-4000-8000-0000000000b1', '{"k":"v"}');
INSERT INTO tenant_members (tenant_id, user_id, role) VALUES
  ('aaaaaaaa-0000-4000-8000-00000000000a', 'a0000000-0000-4000-8000-0000000000a1', 'owner'),
  ('aaaaaaaa-0000-4000-8000-00000000000a', 'a0000000-0000-4000-8000-0000000000a2', 'admin'),
  ('bbbbbbbb-0000-4000-8000-00000000000b', 'b0000000-0000-4000-8000-0000000000b1', 'owner'),
  ('bbbbbbbb-0000-4000-8000-00000000000b', 'a0000000-0000-4000-8000-0000000000a2', 'admin');
INSERT INTO tenant_profiles (tenant_id, legal_name, tax_id, phone) VALUES
  ('aaaaaaaa-0000-4000-8000-00000000000a', 'Công ty A', '0312345678', '0901234567'),
  ('bbbbbbbb-0000-4000-8000-00000000000b', 'Công ty B', '0312345679', '0907654321');

INSERT INTO support_conversations (user_id, guest_token_hash, full_name, email, status)
  VALUES ('a0000000-0000-4000-8000-0000000000a1', '\x01', 'Người Dùng A', 'only_a@example.com', 'open'),
         (NULL, '\x02', 'Khách Cũ', 'ONLY_A@example.com', 'open'),   -- same e-mail typed as a guest
         ('a0000000-0000-4000-8000-0000000000a2', '\x03', 'Người Chung', 'shared@example.com', 'open');
INSERT INTO support_messages (conversation_id, role, content)
  SELECT id, 'customer', 'Tin nhắn hỗ trợ' FROM support_conversations;
INSERT INTO customer_inquiries (user_id, full_name, email, phone, company, topic, message, source, status)
  VALUES ('a0000000-0000-4000-8000-0000000000a1', 'Người Dùng A', 'only_a@example.com', '0901234567', 'Công ty A', 'general', 'Cần tư vấn', 'website', 'new'),
         (NULL, 'Khách', 'only_a@example.com', '0900000000', 'X', 'general', 'Liên hệ khi chưa đăng nhập', 'website', 'new'),
         ('a0000000-0000-4000-8000-0000000000a2', 'Người Chung', 'shared@example.com', '0902222222', 'Y', 'general', 'Của người chung', 'website', 'new');

-- one set of business data per tenant (id prefix differs by tenant letter)
DO $seed$
DECLARE
  t record;
  host uuid; cfg uuid; sess uuid; conn uuid; binding uuid; byok uuid;
BEGIN
  FOR t IN SELECT * FROM (VALUES
      ('aaaaaaaa-0000-4000-8000-00000000000a'::uuid, 'a0000000-0000-4000-8000-0000000000a1'::uuid, 'A'),
      ('bbbbbbbb-0000-4000-8000-00000000000b'::uuid, 'b0000000-0000-4000-8000-0000000000b1'::uuid, 'B')) v(tid, uid, tag) LOOP
    host := gen_random_uuid(); cfg := gen_random_uuid(); sess := gen_random_uuid(); conn := gen_random_uuid(); binding := gen_random_uuid();
    INSERT INTO ai_hosts (id, tenant_id, name) VALUES (host, t.tid, 'KOL ' || t.tag);
    INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES (cfg, host, t.tid, 1, 'active');
    INSERT INTO platform_connections (id, tenant_id, platform, external_account_id, account_name, access_token, refresh_token)
      VALUES (conn, t.tid, 'facebook', 'page-' || t.tag, 'Trang ' || t.tag, 'SECRET-PAGE-TOKEN-' || t.tag, 'SECRET-REFRESH-' || t.tag);
    INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id,
        status, scheduled_start_at, actual_start_at, actual_end_at)
      VALUES (sess, t.tid, host, cfg, 'Phiên ' || t.tag, 'tiktok', 'acc', conn, 'ended', now() - interval '2 hours', now() - interval '2 hours', now() - interval '1 hour');
    INSERT INTO ai_runtime_terminal_outcomes (tenant_id, stream_session_id, generation, runtime_session_id, terminal_record_id, record_hash,
        terminal_phase, reason_code, business_outcome, source, terminal_sequence, first_ai_broadcast, terminal_at, recorded_at)
      VALUES (t.tid, sess, 'g1', 'rt1', 'tr:' || substr(md5(t.tag) || md5(t.tag || 'x'), 1, 64), repeat('b', 64), 'ended', 'normal_end', 'ENDED', 'runtime', 1, true, now(), now());
    INSERT INTO live_credit_session_meters (tenant_id, business_session_id, runtime_session_id, generation, billed_ms_total)
      VALUES (t.tid, sess::text, 'rt1', 'g1', 120000);
    INSERT INTO live_credit_ledger_entries (tenant_id, entry_kind, direction, amount_ms, actor_id, reason_code, idempotency_key)
      VALUES (t.tid, 'grant', 'credit', 600000, 'admin', 'plan purchase', 'seed:' || t.tag);
    INSERT INTO platform_live_comment_bindings (id, tenant_id, session_id, platform_connection_id, platform, external_account_id, connection_revision_at, state)
      VALUES (binding, t.tid, sess, conn, 'facebook', 'page-' || t.tag, now(), 'discovering');
    INSERT INTO facebook_live_bindings (id, tenant_id, session_id, platform_connection_id, page_id) VALUES (binding, t.tid, sess, conn, 'page-' || t.tag);
    INSERT INTO facebook_comment_quarantine (tenant_id, session_id, binding_id, platform_connection_id, external_account_id, external_live_id,
        source_comment_id, author_id, author_name, message, reason, content_hash, observed_at)
      VALUES (t.tid, sess, binding, conn, 'page-' || t.tag, 'live-1', 'c1', 'viewer-' || t.tag, 'Người Xem ' || t.tag, 'Bình luận ' || t.tag, 'facebook_created_time_missing', repeat('c', 64), now());
    INSERT INTO viewer_profiles (tenant_id, platform, platform_user_id, display_name) VALUES (t.tid, 'facebook', 'viewer-' || t.tag, 'Người Xem ' || t.tag);
    INSERT INTO stream_chat_events (tenant_id, session_id, platform, external_message_id, user_id, username, display_name, message, occurred_at)
      VALUES (t.tid, sess, 'facebook', 'm1', 'viewer-' || t.tag, 'xem' || t.tag, 'Người Xem ' || t.tag, 'Xin chào ' || t.tag, now());
    INSERT INTO platform_comment_inbox (tenant_id, session_id, platform, external_account_id, external_message_id, canonical_dedupe_key, content_hash,
        idempotency_key, source, author_id, author_username, message, normalized_text, canonical_payload, occurred_at, raw_event_id)
      VALUES (t.tid, sess, 'facebook', 'page-' || t.tag, 'cm1', repeat('d', 64), repeat('e', 64), 'idem-' || t.tag, 'facebook_comment', 'viewer-' || t.tag,
        'xem' || t.tag, 'Bình luận ' || t.tag, 'binh luan ' || t.tag, '{"text":"x"}'::jsonb, now(), 'raw-' || t.tag);
    INSERT INTO moderation_queue_items (tenant_id, session_id, source_type, subject_type, content_hash, author_id, author_username, content_text)
      VALUES (t.tid, sess, 'chat_message', 'comment', repeat('f', 64), 'viewer-' || t.tag, 'xem' || t.tag, 'Bình luận ' || t.tag);
    INSERT INTO ai_requests (tenant_id, request_id, idempotency_key, event_type, status, payload_hash, request_payload, response_payload)
      VALUES (t.tid, 'r-' || t.tag, 'ik-' || t.tag, 'comment.reply', 'completed', repeat('a', 64),
              jsonb_build_object('author', 'viewer-' || t.tag, 'text', 'xin chào'), jsonb_build_object('answer', 'chào viewer-' || t.tag));
    INSERT INTO ai_responses (tenant_id, event_id, event_type, payload)
      VALUES (t.tid, 'e-' || t.tag, 'reply', jsonb_build_object('to', 'viewer-' || t.tag));
    INSERT INTO webhook_events (source, event_id, event_type, tenant_id, signature_valid, payload_hash, raw_payload, status)
      VALUES ('facebook', 'w-' || t.tag, 'comment', t.tid, true, repeat('a', 64), jsonb_build_object('from', 'viewer-' || t.tag), 'processed');
    -- a decoy: the viewer id with a wildcard must not widen the redaction
    INSERT INTO ai_requests (tenant_id, request_id, idempotency_key, event_type, status, payload_hash, request_payload, response_payload)
      VALUES (t.tid, 'decoy-' || t.tag, 'ikd-' || t.tag, 'comment.reply', 'completed', repeat('a', 64),
              jsonb_build_object('author', 'someone-else'), jsonb_build_object('answer', 'ok'));
    INSERT INTO product_catalog_items (tenant_id, name) VALUES (t.tid, 'Sản phẩm ' || t.tag);
    INSERT INTO scripts (tenant_id, title, content) VALUES (t.tid, 'Kịch bản ' || t.tag, 'Nội dung ' || t.tag);
    INSERT INTO tenant_audit_events (tenant_id, actor_user_id, action, target_type, target_id) VALUES (t.tid, t.uid, 'profile.update', 'tenant_profile', t.tid::text);
    -- BYOK avatar (000098, wave-2 tavus + avatar_params from 000099): a connection with ciphertext, a private avatar that uses it, pinned by the host configuration
    -- (the RESTRICT reference that erasure has to order correctly).
    byok := gen_random_uuid();
    INSERT INTO tenant_avatar_connections (id, tenant_id, provider, label, secret_ciphertext, secret_key_id, secret_hint)
      VALUES (byok, t.tid, 'tavus', 'Tavus ' || t.tag, '\x00112233445566778899aabbccddeeff', 'k1', '1234');
    INSERT INTO avatar_catalog (slug, display_name, gender, language, kind, provider_ref, sample_line, tier, owner_tenant_id, connection_id, avatar_params)
      VALUES ('byok-seed-' || lower(t.tag), 'Avatar ' || t.tag, 'female', 'vi', 'tavus_face', 'r4067604db72', 'xin chao', 'standard', t.tid, byok, '{"pal_id": "pb87e71797da"}');
    UPDATE ai_host_configs SET avatar_catalog_id = (SELECT id FROM avatar_catalog WHERE slug = 'byok-seed-' || lower(t.tag)) WHERE id = cfg;
  END LOOP;
END
$seed$;
COMMIT;
