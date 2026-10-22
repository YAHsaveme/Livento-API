# Operational inbox (phase 1)

Default OFF: `LIVENTO_NOTIFICATION_INBOX_ENABLED=false`. Activation requires operator approval; never enables email delivery, Facebook calls, GPU or avatar providers. Frontend has a separate default-off `VITE_NOTIFICATION_INBOX_ENABLED` build flag. Keep session-history and other existing flags unchanged.

Migration 085 installs a minimal recipient inbox and an atomic email-outbox insert trigger for payment_received, credit_granted, balance_low, credit_exhausted and session_ended. Business rollback rolls back both intents. Auth OTP and arbitrary email payloads are excluded. The recipient must still be an active workspace member. Source keys are hashed and unique per tenant/recipient; replay after email-payload retention cannot duplicate an inbox intent. No historical backfill. In-app creation does not mean email delivery or user read.

Customer-service exposes authenticated GET `/api/v1/workspaces/{tenantID}/notifications/` and PUT `.../{notificationID}/read`. Both require verified merchant identity and a fresh database membership check. The recipient is derived from the JWT, never request input. List uses descending created_at/id keyset pagination (default25, max100), and unread_count covers the whole visible recipient scope. PUT accepts an empty body, is idempotent and returns 404 for another recipient's item. Responses are no-store; no raw email address, provider token or event payload is returned. Canonical OpenAPI: `docs/openapi/notifications.openapi.json`; Web mirror and generated DTO hash must match. No realtime/SSE event can mark an item read.

With the backend flag enabled, a cancellable customer-service worker reads stored Facebook connection status/expiry once per minute (20s timeout, at most100 connections and100 stale alerts per transaction). It sends warnings within7days and expired alerts to current active owner/admin recipients. It never contacts Facebook or refreshes tokens. Reconnection, role/membership loss and superseded warnings resolve alerts on subsequent scans. Each batch advances a UUID cursor and wraps after the last connection; large inventories take multiple scans. Multiple worker instances may safely race using the unique source key. There is no promise of immediate provider detection or delivery.

Visible items expire after90days. Expiry hides items; this phase does not delete retained intent/read evidence. Down migration deliberately preserves both evidence and producer; code rollback disables the worker/API flag and restores source/image/nginx/env, rather than deleting data. Define retention/purge policy separately before automatic deletion.

The Studio bell polls while visible and refreshes on open without marking anything read. Only the explicit read button sends PUT. Identity/workspace changes unmount the private cache; generation guards reject old reads. 401/403 erase visible cached items; a transient failure labels retained data stale. Navigation actions are a finite enum, never a server-provided URL. Resource context is optional; navigation opens the corresponding workspace module. Reports use the independently approved session-history flag.

Proofs: real isolated PostgreSQL atomicity, dedupe, paging, concurrent idempotent reads, cross-tenant/recipient denial, revoked membership, restricted-role RLS, expiry supersession and HTTP flag/body rules. `scripts/test-platform-admin-postgres.sh` requires all four named inbox tests on a fourth disposable DB. Studio browser proofs cover390/1280 widths, explicit read, failed refresh, workspace race, revoked permission, identity reset, keyboard focus and overflow. No live customer or provider operation is necessary.

Deferred: marketing/preferences/quiet hours, push/SMS, realtime delivery, global inbox, historical import, provider receipt tracking and automatic purge.


## QA repairs (migration 000086)

### Terminal session recovery (QA-05) and rollout
- A database trigger records an intent row in the SAME transaction as a stream_sessions status change from a NON-terminal status to ended/failed/canceled. Kafka stays the low-latency wake-up; the customer worker (every 15s, <=20 intents, 20s deadline, `FOR UPDATE SKIP LOCKED`) repairs a lost publish. Receipts, email, inbox and the acknowledgement commit atomically; Kafka replay uses the same receipt, so nothing is sent twice.
- An intent is processed only 30s after creation (Kafka gets first chance; outcome/meter rows settle). A failing intent backs off (30s doubling, max 1h) and does not block others.
- ROLLOUT MILESTONE = the moment migration 000086 commits. There is no backfill, and a terminal->terminal correction of a historical session creates no intent, so the 52 historical terminal sessions are never mailed. Never add an ad-hoc scan of historical sessions.
- Kill switch: `TERMINAL_NOTIFICATION_RECONCILER_ENABLED=false` stops the worker (default true; intents keep accumulating and are sent when re-enabled, so re-enable within the dedupe/retention window or delete stale rows first). Sending is still governed by `EMAIL_OUTBOX_ENABLED`.
- Down is a deliberate no-op that keeps the table and trigger (preserves pending intents); old code leaves new intents pending until the upgrade is redone. Table: RLS enabled without policy and no PUBLIC grant, like the existing service-owned tables; only the owning service role touches it. Up is re-runnable. Back up before applying and verify the trigger and schema version 86 are clean (not dirty).

### Google OAuth browser contract (QA-02)
`GET /api/v1/auth/google/login?returnTo=<path>` stores a sanitized `returnTo` (HttpOnly cookie, 5 min) and redirects to Google. `GET /api/v1/auth/google/callback` ALWAYS answers a browser 303 (never JSON):
- Success: sets the HttpOnly refresh/remember cookies (same as password login, Path `/api/v1/auth`) and redirects to `{base}/dang-nhap?oauth=complete&returnTo=<url-encoded internal path>`. The Studio login page must then call `POST /api/v1/auth/refresh` with header `X-Livento-Client: web` to obtain the access token, then navigate to `returnTo`. No token is ever in a URL.
- Failure (bad/missing state, user denied, code missing, provider/usecase error, disabled account, OAuth not configured): clears oauth cookies and redirects to `{base}/dang-nhap?error=oauth_failed` (single generic code).
- `returnTo` allow-list: internal absolute path only, whose cleaned path is `/studio`, `/tham-gia` or `/thanh-toan` (or below them); query and fragment kept (invitation token, checkout plan). Anything else (absolute URL, `//`, backslash, control chars, `..` escape, `/dang-nhap`, `/api/...`) becomes `/studio`.
- `{base}` = env `AUTH_WEB_BASE_URL` (Studio origin only, e.g. `https://livento.vercel.app`, no path); empty (default) = same-origin relative redirect, correct when `/api/*` is served behind the Studio host. The refresh cookie is set on the host that received the callback, so GOOGLE_REDIRECT_URL must point at the Studio host (or a host sharing its cookie scope).

### Facebook alert (QA-09)
Resolved Facebook expiry alerts reactivate only if the same current saved connection+expiry again qualifies for an active owner/admin. Reactivation becomes unread with a fresh visible 90-day window; still-active alerts keep their read state and are not duplicated. Role loss and reconnect resolution remain unchanged.
