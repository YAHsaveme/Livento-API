# System email (transactional) — M5 part 1

Brief: `FINISH_M5_SYSTEM_EMAIL_BRIEF.md` (spec repo). Migration `000059_email_outbox`
(renumber at merge if the chain moved). Service: **customer-service**. This slice adds a durable
queue, a sending worker and the Vietnamese templates. It does **not** yet wire the producers that
live outside customer-service (usage-service low/exhausted credit, the Kafka `stream.session.ended`
consumer) — that is M5 part 2.

## Status: SENDING DISABLED

| Variable | Default | Meaning |
|---|---|---|
| `EMAIL_OUTBOX_ENABLED` | `false` | Master switch of the **sending worker only**. Off: no worker runs, nothing is sent. Producers still record the intent, so nothing is lost — the backlog drains when it is switched on. |
| `EMAIL_OUTBOX_INCLUDE_ADMINS` | `false` | Widens the recipient of a tenant-level email from the owner to owners **and** admins. |
| `EMAIL_OUTBOX_INTERVAL` | `15s` | Worker cadence. A pass also runs immediately at start-up. |
| `EMAIL_OUTBOX_LEASE` | `2m` | How long one worker owns a claimed message. Must not be shorter than the send timeout; the worker raises it if it is. |
| `EMAIL_OUTBOX_SEND_TIMEOUT` | `30s` | Deadline of one SMTP send. `gomail` has no timeout field, so `pkg/mailer` enforces this itself. |
| `EMAIL_OUTBOX_MAX_ATTEMPTS` | `5` | Attempts before a message is `dead`. One more than the backoff steps. |
| `EMAIL_OUTBOX_MAX_PER_TICK` | `20` | Messages claimed per pass. Worst case of one pass is `MAX_PER_TICK × SEND_TIMEOUT`. |
| `EMAIL_OUTBOX_RETENTION_DAYS` | `30` | Finished messages (`sent`, `dead`, `cancelled`) are **deleted** after this many days: the address and the render payload are personal data with no further use once the message is resolved. |

Do not enable in any environment until Main Management records activation **and** real SMTP
credentials exist. Enabling with the default Mailtrap sandbox values sends nothing to a customer.

## How it works

1. **Producers write the intent, never the send.** The settlement and credit-grant paths of
   customer-service write into `email_outbox` **inside the transaction they already own** (the
   `SettlementNotifier` port that M3 defined). A settlement cannot commit without its notification
   intent, and a failed write rolls the settlement back so the provider can retry — the existing M3
   suite asserts exactly this.
2. **One row per recipient.** A recipient is the tenant owner; admins too when
   `EMAIL_OUTBOX_INCLUDE_ADMINS=true`. Inactive accounts and blank addresses are skipped.
3. **`dedupe_key` = event + template + recipient** (`payment_received:<order_id>:<user_id>`). A
   replayed webhook or a repeated Kafka delivery produces the same key and therefore one row.
   `payment_received` and `credit_granted` are distinct keys, so one order legitimately produces both.
4. **The worker claims with `FOR UPDATE SKIP LOCKED`** and takes an explicit lease, so two instances
   never work the same row.
5. **Transient failure** → back to `pending` with `next_attempt_at` after **1m / 5m / 30m / 6h**.
   **Attempts spent, or an unrenderable template** → `dead`. There is no `failed` state: a delivery
   error is either retryable or final, and it never breaks the business that queued the message.
6. **Retention** deletes terminal rows past the window on every pass.

### Delivery is at-least-once — read this before counting anything

A process that dies after SMTP accepted the message but before the row is marked `sent` leaves a
`sending` row. Its lease lapses, the sweeper returns it to `pending`, and it is **sent again**.
Duplicates are therefore possible in exactly that window; losing a notification is not. Nothing may
treat the number of rows as the number of emails a customer received, and no downstream counter
should be incremented from a send.

### A stale worker cannot lie about a result

Every result write is fenced on **the attempt count the claim returned** (`WHERE id = … AND
status = 'sending' AND attempts = …`), not on `status` alone. Scenario: worker A claims a message, its
SMTP send hangs past the lease, the sweeper returns the row to pending, worker B claims it — and then
A wakes up. With a `status`-only fence, A would match **B's** row and mark it delivered while B is
still sending. The attempt count makes A's write match nothing.

### Data deletion

`CancelSystemEmailsForRecipient` sets `cancelled` on every `pending` **and `sending`** row of one
person. A worker holding such a row has its later result write refused by the fence, so it neither
resurrects the row nor sends again. A message SMTP has already accepted cannot be recalled; the
promise is only that no further message goes out. `scripts/ops/erase-tenant.sql` deletes
`email_outbox` rows automatically (the table carries `tenant_id` and is not in its `retained` list).

## Operating it

* Backlog and failures:
  `SELECT status, count(*), min(created_at) FROM email_outbox GROUP BY status;`
* What is failing and why: `SELECT id, template, attempts, last_error FROM email_outbox WHERE status IN ('pending','dead') ORDER BY attempts DESC LIMIT 20;`
  `last_error` is a short label (`smtp_timeout`, `smtp_error`, `render_failed`), never the raw SMTP
  response and never the payload.
* A message stuck in `sending` after a crash recovers by itself once `locked_until` passes.
* Re-queueing a `dead` message: reset it deliberately, and only after understanding why it died —
  `UPDATE email_outbox SET status='pending', attempts=0, next_attempt_at=now() WHERE id = '<id>';`
  The `dedupe_key` still prevents a second copy of the same event from being queued.
* Turning sending off is safe at any time: the worker stops, rows accumulate, and switching it back on
  drains them. No backlog is lost by pausing.

## Tests

* `cmd/customer-service/internal/usecase/email_outbox_test.go` — rendering failures, the retry
  schedule, the attempt budget, a hanging sender, a cancellation racing a send, and the batch
  surviving one bad message. No database needed.
* `cmd/customer-service/internal/notification/templates_test.go` — every template, HTML escaping of
  hostile payloads, and an unmeasured value rendering as "chưa có dữ liệu" rather than 0.
* `cmd/customer-service/internal/repository/email_outbox_postgres_test.go` — real PostgreSQL: the
  idempotent enqueue, `SKIP LOCKED` under two workers, lease recovery, the stale-worker fence, a
  cancellation during a send, retention over every terminal state, the tenant-scoped recipient lookup,
  and a rolled back settlement leaving no email behind.
* `scripts/test-m5-postgres.sh` (disposable PostgreSQL): all of the above, and it fails if any test
  skipped.

## Not verified here

Real SMTP delivery. Every test uses a fake sender; the first proof against a real server needs the
SMTP host/user/password from Anh and has not been run.
