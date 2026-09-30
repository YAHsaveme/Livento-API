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
  removed. The function is owned by the `NOLOGIN` role `p0_media_scanner`, the only role the two
  SELECT-only scan policies (`p0_media_sessions_scanner_select`,
  `stream_sessions_p0_media_scanner_select`, Facebook rows only) apply to. That role holds
  `SELECT` on five `stream_sessions` and four `p0_media_sessions` columns only, and nobody can
  assume it (the migration drops the migrator's membership after the ownership change).
  `EXECUTE` is revoked from `PUBLIC`; the migration grants it (with grant option) to the migration
  role, and you grant it to the worker's role.
- The migration role needs `CREATEROLE` (to create `p0_media_scanner` once). The role is
  cluster-wide and is kept by the down migration.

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
GRANT SELECT ON p0_media_evidence_v1 TO livento_app;   -- usage-service role
GRANT EXECUTE ON FUNCTION p0_media_work_v1(integer) TO livento_app;   -- only roles running the media join worker
```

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
existence check keeps the not-found behaviour.
