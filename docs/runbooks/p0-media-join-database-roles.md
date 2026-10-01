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
GRANT EXECUTE ON FUNCTION p0_media_work_v1(integer) TO livento_app;   -- only roles running the media join worker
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

Session transitions to `ending`, `ended`, `canceled` and `failed`, and the emergency-stop and stale-session
sweepers, stop the session's active egress while holding the same per-session egress lock the start takes,
after committing the transition. An egress start re-reads the session under that lock, so after any
interleaving either the start stops its own egress or the transition stops it. Every stop has its own
15 s deadline; a failed stop is returned as `egress could not be stopped` with the egress id (the transition
stays committed) and is retried through `POST .../egress/{id}/stop` or, for P0 sessions, the media-join cleanup.
