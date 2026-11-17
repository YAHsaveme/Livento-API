# Script authoring policy and part repair

Approved by Anh on 2026-10-14: target about six minutes per product, three
whole-script generation actions per business session including the first, and
operator-editable settings. Part repair uses a separate allowance, default ten.
This extends the previously read-only admin dashboard through a separate settings
database identity; the dashboard reader and audit writer keep their old privileges.

## Defaults and authority

Migration 000053 seeds `target_seconds=360`, `full_runs=3`, `part_runs=10`.
The AI connector reads the current policy for new operations. Running batches
retain their original duration. Limits apply to the session across replaced sets;
manual drafting stays available after AI quota is exhausted. Reservations occur
before Runtime dispatch and are not refunded on ambiguous provider/network errors.
Retries with the same operation identity reuse a reservation. Runtime separately
reserves at most two model writes per unit/operation before dispatch, surviving
worker recovery. It does not multiply transport and content retries.

Merchant endpoints, relative to a session's existing merchant-preparation prefix:

| Method | Path | Behavior |
| --- | --- | --- |
| GET | `/policy` | Remaining full/part actions and configured target |
| POST | `/regenerate-part` | `product_id`, `segment_index`, `version_id`, `idempotency_key` |
| GET | `/parts/{productID}/workflows/{workflowID}` | Only workflows belonging to this session's current set/product |

The source version and selected AI part must exist before quota is reserved.
Approved/bound content and a running whole-script batch cannot be repaired.
A successful repair creates an immutable version with siblings pinned to the
displayed version. Failed repair leaves the current version selected. Whole
regeneration also keeps the previous selected script on failure/cancellation.
Manually saved versions without original AI segment IDs cannot be individually
regenerated because their part provenance cannot be verified.

`GET/PUT /api/v1/platform-admin/authoring-settings` requires the existing platform
operator token, rate limit and audit sink. PUT sends the current `version` plus
the three values. Stale versions return `AUTHORING_SETTINGS_CHANGED` (409).
Bounds: duration 60–1200 seconds, whole actions 1–10, part actions 1–100.
Settings update and append-only history are committed together.

## Database identity and rollout

Apply migration 000053 with the existing migrator. Provision a dedicated login
with `NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`, grant membership
only in `platform_admin_settings_<sha256(database-name)[0:16]>`, and set its DSN
as `LIVENTO_PLATFORM_ADMIN_SETTINGS_DATABASE_URL` on platform-admin-service.
Use the existing secret provisioning procedure; never print passwords or DSNs.
The effective role must have no public-schema/database CREATE, table ownership,
merchant data access, DELETE/TRUNCATE, or executable public SECURITY DEFINER
functions. Startup validates these properties. Missing settings DSN returns an
explicit unavailable error for settings while the existing dashboard stays usable.
Do not reuse or widen `LIVENTO_PLATFORM_ADMIN_READ_DATABASE_URL` or the audit login.

Coordinate API, Runtime schema/code, and Web rollout with backups and no active
live session. Deploy Runtime support before exposing the new Web controls.
On rollback restore prior binaries/assets and leave additive schema in place;
down migration 000053 removes policy/history and is unsuitable while new connector
code is running. It retains role membership and the expanded audit route constraint
so existing access/audit evidence remains compatible.

## Script preparation store (migration 000117)

The four script pointers of a session (`merchant_preparation`, `merchant_generation`,
`merchant_generation_budget`, `merchant_part_generation_budget`) live in
`session_script_preparation`, keyed by `(tenant_id, session_id)` with a foreign key to
`stream_sessions`, instead of `ai_runtime_sessions.metadata`. The approved binding
(`merchant_binding`) stays on the runtime row. The migration is additive and issues no
grants; RLS is ENABLE (not FORCE) like `ai_runtime_sessions`, so the owning service role
needs nothing. If ai-connector-service ever runs as a non-owner role, grant (as the owner):

```sql
GRANT SELECT, INSERT, UPDATE ON session_script_preparation TO livento_app;
```

(that role also needs the existing `ai_runtime_sessions` access and `app.current_tenant`
set by the caller, as for the runtime rows.)

A session that predates the table is adopted on first read: the four keys are copied once
from the old metadata (`INSERT ... ON CONFLICT DO NOTHING`), so allowances already spent
are never reset. The old keys are neither modified nor removed. After the copy only the
new table is written. Rollback: restore the previous binary and leave the table in place
(the down migration keeps it while it has rows). The previous binary reads the old metadata
keys, so allowances spent after the migration are not visible to it. Proof on a disposable
database: `scripts/test-script-preparation-postgres.sh`.

## Verification and customer-facing errors

`scripts/test-platform-admin-postgres.sh` runs all migrations, down/up of the admin
extension, effective-role checks, real CAS/history checks, existing dashboard/audit
proof and both gateways in an isolated PostgreSQL 16 container. The atomic session
budget proof runs with the existing isolated terminal-test roles and database.
No integration proof may use a production database.

Quota, stale source, unavailable budget, provider timeout, rejected content and
full-script gate failures have separate messages. Raw provider responses stay out
of customer messages. A recovered factual part is reported as a fallback, with
the remaining AI repair allowance visible. Six minutes is a target, not a guarantee:
approved facts and actual speech speed determine safe delivered duration.

No new paid generation/live benchmark was performed during implementation.
