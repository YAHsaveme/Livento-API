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
- One cross-tenant read exists: the media join worker's `ListMediaWork`. It sets the
  transaction-local `app.p0_media_scan = 'on'`, which opens two SELECT-only policies
  (`p0_media_sessions_worker_scan`, and `stream_sessions_p0_media_scan`, Facebook rows only).
  The setting grants no write.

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

The owner must be a non-superuser with CREATEROLE (the test creates `p010_app`).

## GoLive advisory lock

`WithGoLiveLock` holds a session-level `pg_advisory_lock` on a dedicated connection opened
outside the pool (at most 8 per replica), so the operation's own repository calls can never
starve behind lock holders at any `DB_MAX_OPEN_CONNS`. Closing that connection releases the lock
on every path. Budget 8 extra PostgreSQL connections per stream-service replica.
