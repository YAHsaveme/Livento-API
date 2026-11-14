# Customer feedback (Group UX batch 1)

A signed-in customer files feedback from the Studio (`POST /api/v1/workspaces/{tenantID}/customer/feedback`, contract in
`docs/runbooks/ux-api-batch1.md`): a closed category set, an optional 1–5 rating, a trimmed 2–4000 code-point message and
a follow-up consent flag. PostgreSQL enforces the rolling 5 submissions / 10 minutes limit per user; idempotent replays
return the original record and never write again.

## Team email on a new submission

Same shape as the media orders team email (`docs/runbooks/media-orders.md`): when a NEW feedback row commits
(an idempotent replay queues nothing), one message per recipient is queued in the same transaction via the shared
`email_outbox` queue. The notice is Vietnamese and shows exactly what the admin Feedback page shows — category, stars,
a ≤200-rune excerpt of the message, workspace name, time, follow-up consent and an optional link to the admin page.
It carries no contact details. Queueing is best effort in a savepoint: an email problem is logged and never fails the
submission. Mail actually leaves only while `EMAIL_OUTBOX_ENABLED=true` (the shared sending worker).

## Configuration (all optional; the feature is OFF by default)

| Variable | Service | Default | Meaning |
|---|---|---|---|
| `FEEDBACK_TEAM_NOTIFY_ENABLED` | customer-service | `false` | Switch for the internal email on a new submission. Needs the list below; no valid list = nothing is sent. Never fails a submission. |
| `FEEDBACK_TEAM_NOTIFY_EMAILS` | customer-service | empty | Comma-separated bare addresses, at most 5 (`FEEDBACK_TEAM_NOTIFY_ENABLED` does nothing without it). One bad entry disables the feature (logged). |
| `FEEDBACK_TEAM_NOTIFY_ADMIN_URL` | customer-service | empty | Optional https link of the admin Feedback page shown as a button; omitted when empty or not https. |

The recipient list and the admin link are feedback-specific variables (mirroring the media orders pattern), not the
shared `MEDIA_ORDERS_TEAM_NOTIFY_EMAILS` / `MEDIA_ORDERS_TEAM_NOTIFY_ADMIN_URL`, so the two teams can be paged separately.
