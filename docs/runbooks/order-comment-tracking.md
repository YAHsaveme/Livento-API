# Chốt qua comment (order tracking from live comments)

Service: `ai-connector-service`. Migration: `000097_order_comment_tracking`. Contract for the Web:
`023-prep/ORDER_TRACKING_API_CONTRACT_2026-11-01.md` (routes under
`/api/v1/workspaces/{tenantID}/ai-runtime/sessions/{sessionID}/order-tracking[/settings]`).

It counts comments of the form `chốt <MÃ> [số lượng]` per configured product code. It is **not a sale**: no
stock, reservation or revenue; the Studio always labels it "Chưa xác nhận bán".

## Flags (all default OFF)

| Switch | Where | Effect when off |
|---|---|---|
| `LIVENTO_ORDER_TRACKING_ENABLED` | ai-connector-service env | No comment is parsed, nothing is written, the three routes answer `404 ORDER_TRACKING_DISABLED`, no sweeper runs. |
| `settings.enabled` | per session (PUT settings) | Comments of that session are not counted; reads still show what was counted. |
| `VITE_ORDER_TRACKING_ENABLED` | Studio build | No API call, no UI. |

## How a comment is counted

`LiveChatInputUsecase.HandleChatEvent`, after provenance/moderation and before context/budget/Q&A: a cheap
prefilter (`chot` after normalisation), then the session config, the pure parser
(`usecase/order_intent_parser.go`, golden table in its test) and ONE transaction
(`repository/postgres_order_tracking.go`): lock the session settings row, dedupe by
`source_hash = sha256(tenant, session, platform:comment id)`, person claim (recorded / repeat / needs_review),
result insert, stats update, watermark +1, purge of person keys of this tenant's sessions ended > 24 h ago.
The comment always continues to normal Q&A. A database error is logged and returned only after the Q&A step, so
the broker redelivers; both steps are idempotent (source hash / AI request claim).

Hidden Facebook authors (`facebook-hidden:` id or `facebook_author_hidden`) are never counted as people; one such
recorded comment switches the session to `count_mode = comments` ("lượt chốt").

## Privacy and retention

- No comment text, name, author id, phone or link is stored, returned or logged; results keep code, quantity,
  time, identity mode (`known`/`hidden`) and a fixed reason code.
- `order_intent_claims.actor_key` = HMAC-SHA256(per-session 32-byte secret, platform, account, author id). Claims
  and the secret are deleted 24 h after the session ended; the distinct people count stays frozen in
  `order_intent_stats`.
- Results expire 90 days after tracking started (`expires_at`); GET then answers `410 ORDER_TRACKING_EXPIRED`.
- Comments are counted only between `tracking_started_at` and the session end, and only delivered within 24 h of
  the end (drain window).
- The hourly sweeper (`SweepOrderTracking`) runs without a tenant context, so it needs the service role that OWNS
  the tables (current production setup, RLS is ENABLE not FORCE). With a non-owner role it removes nothing; the
  per-ingest purge then only covers tenants that keep streaming.

## Database roles

The migration issues no grants. If ai-connector-service ever runs as a non-owner role, grant (as the owner):

```sql
GRANT SELECT ON stream_sessions, stream_session_products, product_catalog_items TO livento_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON session_order_settings, session_order_codes, order_intent_results,
    order_intent_claims, order_intent_stats TO livento_app;
```

Every statement already sets `app.current_tenant` in its transaction, so RLS works for such a role.

## Rollout

1. Merge and deploy with the flag off (migration is additive; nothing runs).
2. Test environment: `LIVENTO_ORDER_TRACKING_ENABLED=true`, restart ai-connector-service; Web flag on.
3. Live test: 2 comments from 2 accounts + 1 hidden-author comment; check the table and `count_mode`.
4. Enable for the shop.

## Rollback

Turn `LIVENTO_ORDER_TRACKING_ENABLED` off and restart; **keep the tables**. The down migration is for development
only: it keeps the tables (NOTICE) when any result exists, otherwise drops them; `000097` up is re-runnable.

## Proof

`bash scripts/test-order-tracking-postgres.sh` (Docker, disposable `postgres:16` pinned image, all migrations,
000097 down/up, restricted NOSUPERUSER NOBYPASSRLS non-owner role, no SKIP allowed): dedupe under 100 parallel
deliveries, people/repeat/quantity change, hidden authors, RLS cross-tenant isolation, drain window, TTL purge and
retention, plus the parser golden table, ingest hook and HTTP contract tests.
