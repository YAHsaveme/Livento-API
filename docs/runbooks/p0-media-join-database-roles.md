# P0 media join: database roles and row-level security

Applies to migration `000046_p0_media_join` (P0-FB-010; the number is provisional until merge).

## What the migration enforces

- `p0_media_sessions` and `p0_media_health_intervals` have `ENABLE` and `FORCE ROW LEVEL SECURITY`.
  FORCE makes the tenant policy bind the table owner too, so the owner role the services
  connect as today no longer sees other tenants' rows.
- Every access sets the transaction-local `app.current_tenant`
  (`PostgresP0MediaRepository.tenantTx`). A reader that sets nothing sees nothing.
- `p0_media_evidence_v1` is `security_invoker`, so its readers (usage-service) get the same
  filter. A reader must set `app.current_tenant` in its transaction, as usage-service already does.
- One cross-tenant read exists: the media join worker's `ListMediaWork`. It calls the
  `SECURITY DEFINER` function `p0_media_work_v1(limit)`, which returns only
  `(tenant_id, session_id)`. No policy is opened by a session setting: any SQL-capable role can
  `SET` a custom setting, so the earlier `app.p0_media_scan` design gave no isolation and has been
  removed. The function is owned by a `NOLOGIN` scanner role, one per database
  (`p0_media_scanner_` plus the first 16 hex characters of `sha256(database name)`, so any two
  database names get distinct roles and the name always fits PostgreSQL's 63-byte limit), the only role the two SELECT-only scan policies
  (`p0_media_sessions_scanner_select`, `stream_sessions_p0_media_scanner_select`, Facebook rows only)
  apply to. That role holds `SELECT` on a handful of columns only. `EXECUTE` is revoked from `PUBLIC`;
  the migration grants it (with grant option) to the migration role, and you grant it to the worker's role.
- Who can assume the scanner role: superusers, and the CREATEROLE migrator that created it (PostgreSQL
  gives a role's creator ADMIN OPTION on it, and only a superuser can revoke that). The migration removes
  its own temporary membership, so the migrator cannot `SET ROLE` to it without re-granting itself. The
  migrator owns the schema and can already do everything; the application role cannot assume it.
- Migration requirements: PostgreSQL 16 (`GRANT ... WITH SET`), and a migration role that is a superuser
  or has `CREATEROLE`. The per-database role name lets a different CREATEROLE role migrate a second
  database of the same cluster. If a role of that name already exists and the migrator has no ADMIN
  OPTION on it, the migration stops with the exact statement to run. A superuser then runs once
  `GRANT <scanner role named in the error> TO <migrator> WITH ADMIN OPTION;` and reruns the migration.
  The down migration drops the role when the migrator may, otherwise keeps it (NOTICE).
- `scripts/qa/test-migration-000046-roles.sh` tests the four migrator shapes (superuser, creating
  CREATEROLE role, a different CREATEROLE role on a second database, pre-existing role) on a
  disposable cluster.

## What FORCE cannot do (deployment step, Main Management item)

PostgreSQL always bypasses RLS for superusers and roles with `BYPASSRLS`. The Compose
`POSTGRES_USER` (`livento`) is a **superuser** in the official image, and `.env.example`
uses it as the application DSN. Against that role, the tenant policies and the D3 view
filter do nothing, FORCE or not. To make isolation real in an environment, run services
as a non-superuser, non-BYPASSRLS role:

```sql
-- once, as a superuser
CREATE ROLE livento_migrator LOGIN PASSWORD '...' ;   -- owns the schema, runs migrations
CREATE ROLE livento_app      LOGIN PASSWORD '...' NOSUPERUSER NOBYPASSRLS;
ALTER DATABASE livento OWNER TO livento_migrator;
-- after migrations, as livento_migrator
GRANT SELECT, INSERT, UPDATE, DELETE ON p0_media_sessions, p0_media_health_intervals TO livento_app;
GRANT EXECUTE ON FUNCTION p0_media_work_v1(integer), p0_egress_due_v1(integer) TO livento_app;   -- only roles running the media join worker / stream scheduler
GRANT SELECT, INSERT, UPDATE ON session_egress_ledger TO livento_app;  -- egress ledger, see the last section
```

The usage-service role reads `p0_media_evidence_v1`, which is `security_invoker`: the reader needs
`SELECT` on the view **and** on the base-table columns it exposes, or the read fails with
`permission denied for table p0_media_sessions`. If usage-service does not use the full-CRUD
`livento_app`, grant exactly this (column-level keeps `cleanup` and the other fields out):

```sql
GRANT SELECT ON p0_media_evidence_v1 TO livento_usage;
GRANT SELECT (media_evidence_id, tenant_id, stream_session_id, runtime_session_id, generation,
              first_broadcast_at, destination_id, egress_id, media_last_ok_at, platform_last_ok_at)
    ON p0_media_sessions TO livento_usage;
```

It must also set `app.current_tenant` in its transaction. The test
`TestP0MediaEvidenceViewReadableWithDocumentedUsageGrants` runs this exact grant set.

Run migrations as `livento_migrator` and point every service `DATABASE_URL` at `livento_app`
(other tables keep their existing grants; only the P0 tables were tightened here).
A non-owner role is subject to RLS without FORCE; FORCE additionally covers the owner shape.
Until this is done, do not describe P0 media evidence as tenant-isolated at the database layer;
the application `WHERE tenant_id` predicates remain the only guard on a superuser DSN.

## Verifying

`cmd/stream-service/internal/repository` integration tests run every repository test as the
non-superuser table owner and as a non-owner role, and refuse to run as a superuser
(that would pass vacuously). They need a fresh disposable database per run:

```
LIVENTO_P010_TEST_DATABASE_URL=postgres://<owner>:<pw>@127.0.0.1:PORT/livento_p010_test
```

The owner must be a non-superuser with CREATEROLE (the test creates `p010_app`). The tests
include a non-owner role that sets `app.p0_media_scan` and must see no other tenant's rows.

## GoLive advisory lock

`WithGoLiveLock` and `WithEgressStartLock` (the latter reached by the media join worker, each with
its own budget of 8) hold a session-level `pg_advisory_lock` on a dedicated connection opened
outside the pool (at most 8 per replica), so the operation's own repository calls can never
starve behind lock holders at any `DB_MAX_OPEN_CONNS`. Closing that connection releases the lock
on every path. Budget 16 extra PostgreSQL connections per stream-service replica. `WithEgressStartLock` no longer
row-locks the session (`FOR UPDATE`); the advisory lock serializes egress starts and a plain
existence check keeps the not-found behaviour. `startEgressLocked` re-reads the session after the
LiveKit start and stops the new egress if the session ended or was canceled meanwhile.

## Egress and session end

Property: **no egress outlives an ending or terminal session.** It holds as follows.

0. Intent first. The egress start, under the per-session lock, writes an INTENT row to
   `session_egress_ledger` (state `starting`, id `pending:<key>`) BEFORE it calls LiveKit, then replaces it by
   the real row (`started`, with the egress id). Every ledger write failure is fatal on every path (start,
   reuse, recovery): without an intent LiveKit is not called; a failed real-row write after a successful start
   stops that egress and fails the call. So an egress cannot exist without a row, not after a crash and not
   after a lost start response.
1. Terminal commit. Every path that makes a session `ending`, `ended`, `canceled` or `failed` (stop, complete,
   cancel, fail, emergency stop, the runtime-failed callback, both stale-session sweepers, the scheduled-end
   claim) runs one function after committing, `afterTerminalCommit`. Tests fail if a committing path does not
   call it.
2. Inline, best-effort stop. It never fails the committed transition and is skipped without a PostgreSQL
   connection or a LiveKit call when the session has no open ledger row (`starting`, `started`, `stop_pending`).
   Request-driven callers use their own deadlines (5 s lock wait, 10 s stop), never the request context, so a
   client disconnect cannot skip it. Scheduler callers are bound by the sweeper tick's budget, so a hung
   LiveKit cannot stall the tick; what was not stopped stays an open row. A failure is logged at ERROR and
   the rows become `stop_pending` (attempts, exponential backoff 30 s to 10 min). The egress start holds the
   same lock for start plus a session re-check, so an interleaved start either stops its own egress or is
   found by the cleanup.
3. Reconciler. The stream scheduler tick calls `ReconcileTerminalEgress` with its OWN budget (derived from the
   process context, not from the sweepers' tick), after the sweepers: terminal sessions (not in the last 10 s)
   with open rows whose next attempt is due, oldest due first, bounded in count and time. It stops their
   egress and closes the rows. An empty LiveKit listing proves nothing, so it closes a row only when the
   session is terminal AND the row is older than 60 s (a `starting` intent whose start never completed is
   thus checked at least twice over a minute); otherwise the row is re-checked after 60 s.
   Watch the log lines `egress cleanup of an ended session failed`, `compensating egress stop failed` and
   `egress ledger write failed`; a row stuck in `stop_pending` with growing `attempts` means LiveKit keeps
   refusing the stop.

Stored room. Every ledger row (the intent and the real row) stores `room_name`, the LiveKit room the egress
is composed in. Cleanup, the reconciler and the settle rule list THAT room, never a room re-resolved later:
the AI-runtime room resolver only knows runtimes in status `active` or `stopping`, so once the runtime is
`stopped` or `failed` it falls back to the default room, which is not where the egress runs. The egress
start refuses to run without a room. A row with an empty `room_name` (written before the column existed) is
treated as INCONCLUSIVE: an empty listing of the resolved room never closes it, it is re-checked every settle
period, and the log line `egress ledger row without a stored room: an empty listing is inconclusive ...`
names the session each time. Such a row closes only when egress is actually found and stopped, or when an
operator closes it:
`UPDATE session_egress_ledger SET state = 'stopped' WHERE tenant_id = '<t>' AND stream_session_id = '<s>'`
run with `SET app.current_tenant = '<t>'` as the table owner, after checking LiveKit (`ListEgress` of the
session's rooms) that nothing is running. A row of a stored room closes on an empty listing only of that
same room, when the session is terminal and the row is older than the settle delay.

A start that LiveKit definitely rejected (the request was never sent, or an `invalid_argument`, `not_found`,
`permission_denied`, `unauthenticated`, `failed_precondition`, `already_exists`, `resource_exhausted`,
`unimplemented` or `out_of_range` response) resolves its intent row immediately. A timeout, a cancellation, an
unavailable server or a lost response is ambiguous and keeps the intent open for the settle rule.

Required for every stream-service, whether `P0_MEDIA_JOIN_ENABLED` is on or off: the `session_egress_ledger`
table (migration 000046) and `EXECUTE ON FUNCTION p0_egress_due_v1(integer)` for the service role, because the
egress start, the terminal-session cleanup and the scheduler reconciler use them for every platform. A role
without the grants does not break lifecycle calls; the scheduler logs ONE error per 10 minutes that names the
missing grant (`stream scheduler egress reconcile cannot run: the service database role lacks EXECUTE on
p0_egress_due_v1(integer) or SELECT/INSERT/UPDATE on session_egress_ledger`) and the reconciler does nothing.

Ledger security. `session_egress_ledger` has `ENABLE` and `FORCE ROW LEVEL SECURITY` with a tenant policy on
`app.current_tenant` like the other tables; every repository call runs in a tenant transaction. The one
cross-tenant read, the reconciler's list of due rows, is the `SECURITY DEFINER` function `p0_egress_due_v1`
(pinned search_path, owned by the scanner role, column-limited SELECT, EXECUTE revoked from PUBLIC and
granted only to the worker role as above). Grants for a non-owner service role:
`SELECT, INSERT, UPDATE ON session_egress_ledger` and `EXECUTE ON FUNCTION p0_egress_due_v1(integer)`.
Due and backoff times are database time.

Behaviour change to know about: `ending` now stops the session's egress for EVERY platform that started an
egress through the runtime API (TikTok and legacy sessions included, not only Facebook P0), when a ledger row
exists. Before, the egress ran until Complete or a sweeper. `RequestStopSession` therefore waits for one
bounded LiveKit call (only for sessions with an egress). The reconciler lists only `ended`, `failed` and
`canceled` sessions, so an `ending` session whose inline stop failed keeps its egress until the stale-ending
sweep (`EndingTimeout`).

Residual risks: an egress started before the ledger existed has no row (only the sweepers' room termination and
the manual `POST .../egress/{id}/stop` cover it); sweeper room termination for a session that never had an
egress is not retried if the tick budget ran out (LiveKit rooms time out on their own); real `ListEgress`
consistency is untested; the P0 media-join worker stops its own egress directly and leaves the ledger row to
be closed by the next cleanup; a role that cannot read `stream_sessions` still lists due rows correctly
because the function runs as the scanner role. Scanner roles named `p0_media_scanner_<sanitized name>` from an
earlier draft of this migration (1dd68fc) are not removed by the down migration.

## Media row claims, writes and recovery (review rounds 5 to 7)

Claim token. `p0_media_sessions.claim_token` is set at every claim and required by every `SaveMediaSession`
(checkpoint or release). A save from a replaced or released claim returns `ErrMediaClaimStale` and changes
nothing; a release clears the token. Each claimed operation runs under a deadline of two thirds of the lease;
the saves that must outlive a cancelled caller use a detached context bounded to 10 s, so the worst case of one
operation is the lease bound plus one bounded write.

Writes that are NOT claim-fenced, and why that is safe: `RecordMediaEvidence` (the single first-broadcast row,
immutable once set by a trigger and `FOR UPDATE`), `OpenMediaInterval` and `CloseMediaInterval` (`ON CONFLICT DO
NOTHING`, close-once trigger, one open interval per source by a unique index) and `MarkMediaObservedOK`
(`GREATEST`, monotonic). None of them touches state, cleanup refs or the lease, and a replay by a stale worker
is idempotent or a no-op.

Publish recovery. A READY session whose media row has `publish_requested_at` set and no committed LIVE is
resolved by the media worker independently of the runtime status, the binding state and the row's generation:
Facebook `UNPUBLISHED` (read through the ownership-proven route) clears the marker; anything else ends the Live
and stops the egress. While a publish was ever requested the cleanup never turns `failed`: it stays `cleaning`
and retries with a backoff of 5 s doubling to 5 min (`cleanup.refs.next_attempt_at`), logging an `audit=
publish_recovery outcome=unresolved` line with the failure class (for an upstream refusal
`upstream_<status>_<code>`).

Error text. No provider text is persisted, logged above debug level, or returned: the ledger `last_error`, the
LiveKit and Facebook-live API responses and returned egress objects carry only a stable class
(`provider_unavailable`, `provider_rejected`, `timeout`, `not_found`, `unknown`).

Upgrade note. Migration 000046 is unmerged and applied nowhere yet. Once it is applied anywhere, further schema
changes (this claim token column included) need a NEW migration with its own up and down, not an edit of 000046.

## Provider-derived output allowlist and the UNPUBLISHED proof (review round 3)

Every field of a provider object that reaches a response, a ledger or audit row, or a non-debug log is
emitted through an allowlist (`pkg/safeerr/allow.go`), not through redaction:

| Field | Emitted |
|---|---|
| egress `error`, `details`, stream `error` (API responses, recording artifact `egress_error`) | stable class: `provider_unavailable`, `provider_rejected`, `timeout`, `not_found`, `unknown`, or empty |
| egress stream `url`, file `location`, `manifest_location` (and artifact `egress_location`) | `scheme://host[:port][/…]`, scheme in rtmp, rtmps, http, https, s3, gs, srt, host a DNS name; otherwise `[redacted]`; user info, path, query dropped |
| file `filename` | `recording.<ext>` for a known extension, else `file`; the provider name is never emitted |
| `session_egress_ledger.last_error` | stable class only (the repository stores `unknown` for anything else) |
| `p0_media_sessions.last_error_class`, `cleanup.last_error_class` | machine code `[A-Za-z0-9_:.-]{0,80}`, else `invalid` |
| platform-connector `provider_status` (internal API and the `facebook_live_bindings.provider_status` column) | `UPPER_SNAKE` up to 40 characters, else `UNKNOWN` |
| platform-connector `stream_health` | `lower_snake` up to 24 characters, else `unknown` |
| ai-connector media evidence validation response | fixed text `media evidence request is invalid` |
| emergency-stop `runtime_error`, LiveKit API error responses | stable class (responses add the sentinel's fixed text) |

A host name and a machine code are emitted by shape; a secret that is itself a valid DNS label is outside the
model (hosts are public names). Livento-authored validation and state errors of the LiveKit API keep their own
text, redacted.

UNPUBLISHED proof. After an ambiguous publish an UNPUBLISHED reading proves nothing: the request may still
land. The intent is cleared only when the observation window (default 3 minutes since `publish_requested_at`,
longer than the 5 s internal call deadline plus the Graph client retries) has passed AND two UNPUBLISHED
readings at least 30 s apart were recorded (`cleanup.refs.unpublished_first_at` / `_last_at`; reads are
throttled to one per 15 s). Any other reading (live, unknown status, read error) takes the end-the-Live and
stop-the-egress path. Residual: a publish request the provider delays beyond the window plus the second reading is outside the
design; the window is configuration (`PublishObservationWindow`).

## Deploy notes and known follow-ups (review round 4)

- Migration 000046 and its grants are required even with `P0_MEDIA_JOIN_ENABLED` off. Once applied anywhere, a later
  schema change (including the claim-token column) needs a new migration, not an edit of 000046.
- Before enabling the media join, wire an alert on the log line `audit=publish_recovery outcome=unresolved`.
- The unfenced media writes (`RecordMediaEvidence`, `Open/CloseMediaInterval`, `MarkMediaObservedOK`) are safe without
  the claim token: immutable-once, conflict-free or close-once, or monotonic; none touches state, cleanup refs or the lease.
- The readiness view reports `media_ready` only while a READY, PUBLISHED or BROADCAST_EVIDENCED media row exists for the
  current generation; a cleaned or failed row clears it. `benignEgressStop` trusts only the twirp codes NotFound and
  FailedPrecondition. PrepareGoLive re-reads the session (READY, binding, media generation) right before it records the
  publish request.
- Follow-ups: LOW-2 (a cleanup that cannot succeed retries every 5 minutes forever; no operator close action); LOW-3 (a
  single LiveHealth read error ends the Live); LOW-4 (an egress never recorded is not stopped by recovery); LOW-6
  (`safeerr.Redact` can leak a key tail when the key is split by zero-width characters; it is only a second line of
  defence behind the allowlists); LOW-7 (`OpenMediaInterval` is unfenced after cleanup).
