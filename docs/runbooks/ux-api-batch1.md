# UX API batch 1 — 2026-10-23

## Feedback and contact contracts

`POST /api/v1/workspaces/{tenantID}/customer/feedback` requires an access JWT,
workspace scope and current active membership checked in PostgreSQL. Body matches
Studio: category (`product`, `livestream`, `ai_quality`, `billing`, `usability`,
`support`, `other`), optional integer rating 1–5, trimmed message 2–4000 Unicode
code points, optional allow_follow_up (false). Unknown fields and bodies over
64 KiB are rejected. Identity, status, source and creation time are server owned.

Optional `Idempotency-Key` follows the checkout key syntax (8–128 characters,
letters/digits/`._:-`). Same user/workspace/key and payload return 200 with the
original record; first write returns 201. Reuse with a different payload returns
409 IDEMPOTENCY_CONFLICT. The existing UUID primary key holds a namespaced retry
identity; no feedback schema change is needed. PostgreSQL serializes submissions
per user and enforces a rolling 5 new records/10 minutes across replicas and
workspaces. The existing httprate middleware also limits attempts per user in
each process (including invalid submissions and retries). 429 includes Retry-After.
The Web client must retain a key across retries to obtain this guarantee.

`GET/PUT /api/v1/customer/profile/contact` is scoped to the JWT user, with a current
active-user check. GET initializes missing consent as unknown. PUT requires both
consents (`unknown`, `opted_in`, `opted_out`) and phone_e164 (nullable). VN mobile
numbers are normalized from 0… to +84… before validation. There is no phone
verification flow: changing/adding/removing a number or opting in an unverified
phone is rejected with 400 PHONE_VERIFICATION_REQUIRED. Email consent and phone
opt-out work; an existing verified phone can be retained with its consent. No
admin reader grants or survey eligibility rules change.

Admin feedback status writes are deferred: platform-admin-service is deliberately
using restricted read views and a separate audit role; adding a mutation needs a
dedicated writer permission/command and audit contract. Granting table UPDATE to
the reader would break that separation.

## Session outcomes

Email retains template/session receipt identity `session_ended`, with finite
`outcome`: completed, failed_to_start, stopped, canceled, credit_exhausted,
interrupted, terminal_unknown. Canonical DB facts determine the result, never
Kafka payload text. Public failure labels come from a closed failure_class map.
Unknown terminal reasons stay unknown. Sub-minute durations show seconds, other
durations show minutes and seconds; unknown values say “Đang cập nhật”. Credit
uses one `formatCredit(ms)` policy, provisionally minutes with fractional values.
Only finalized, clean meters totaling zero permit “Không trừ credit”. Other
meter snapshots are explicitly provisional. Session receipts, outbox leases,
retention and repair intent deduplication are unchanged.

Inbox retains kind session_ended for Web compatibility and adds a finite outcome
field (migration 000087, OpenAPI updated); its title reflects that outcome. Old
receipts get an empty outcome and a neutral title, without inferring old results.
CTA uses `/studio?module=analytics&session={id}` (or module=usage for top-up).
The current Web renders results under analytics, behind VITE_SESSION_HISTORY_ENABLED.
The inspected Web does not yet consume the session query to auto-open a result;
that behavior must be completed in the parallel Web batch. API supplies the correct
canonical session ID. Studio's current workspace must also match that session.

## Release notes

Apply 000087 before deploying customer-service and 000088 before stream-service.
Both are additive, transactional and have a 5-second lock timeout. The index
build uses the repository's normal CREATE INDEX path, so schedule a low-traffic
migration window; retry if lock acquisition times out. No new environment keys.
000087 down refuses to discard populated outcome evidence; prefer roll forward.
Deploy gateway nginx config to route workspace customer paths to customer-service.
Studio frontend nginx already forwards /api/ to gateway preserving the path;
the checked API Caddy config forwards the full request to gateway. Studio-domain
Caddy runtime configuration is outside this worktree and remains unverified.

scheduled_start_at remains required: scheduler, creation validation and history
DTO use non-null time. Removing that requirement safely needs a separate manual
vs scheduled lifecycle change. History now ignores the fake schedule for terminal
sessions; drafts continue to be projects outside results history.
