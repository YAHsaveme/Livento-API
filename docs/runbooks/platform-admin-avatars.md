# Platform administrator: avatar catalog management

Default off. A platform operator can list, create, edit and change the status (active / hidden / retired) of the platform
avatars in `avatar_catalog` without a deployment. There is no delete. API: `docs/openapi/platform-admin.openapi.yaml`
(`/api/v1/platform-admin/avatars`). Callers are the existing allowlisted operator subjects (`LIVENTO_PLATFORM_ADMIN_SUBJECTS`).

## Rules enforced

* Every write needs an `Idempotency-Key` (UUID) and a reason (3..64). The key, the request hash and the exact answer are stored
  in `avatar_catalog_history` in the same transaction as the change; the same key and request returns the original answer, the
  same key with another request or operator is 409. `expected_updated_at` guards against lost updates (409 `AVATAR_CHANGED`).
* New avatars are `hidden`. Activation needs a thumbnail. The last active platform avatar cannot be hidden or retired
  (409 `AVATAR_LAST_ACTIVE`; all writes take one advisory lock, so two parallel requests cannot remove the last two).
  A statement-level database trigger takes that same lock and checks the final statement state, so direct SQL and
  multi-row `UPDATE`s cannot bypass the rule either.
* `slug` and `owner_tenant_id` never change (database trigger, unconditional). `provider_ref` and `kind` never change once any
  `ai_host_configs` or `stream_session_cast_members` row references the avatar (409 `AVATAR_REFERENCED_IMMUTABLE`): the Runtime
  reads them live. To replace an avatar, create a new one, let merchants/operators switch, then retire the old one.
* Thumbnail and image URLs must be https, without user-info or port, on a host listed in
  `LIVENTO_PLATFORM_ADMIN_AVATAR_ASSET_HOSTS` (the service only checks the string, it never fetches it).
* Audited before acting: route `avatars` (reads) and `avatar-commands` (writes). 10 writes per minute per operator.

## Database objects (migration 000082)

* `avatar_catalog_history`: append-only (UPDATE, DELETE and TRUNCATE are refused by triggers).
* Triggers on `avatar_catalog`: update guard, no hard delete of a platform avatar, no TRUNCATE. A private avatar (owner set) still
  goes with its tenant (workspace erasure). Honest limit: the table owner or a superuser can drop a trigger by DDL.
* The update guard is `SECURITY DEFINER` because the restricted role cannot read the two referencing tables: owned by the
  migrator (which must own them, no FORCE RLS; the migration refuses otherwise), `REVOKE ALL ... FROM PUBLIC`,
  `SET search_path = pg_catalog, pg_temp`, every table written as `public.<name>`. A same-named temp table cannot hide references
  (tested). The migrating role must therefore be the owner of those tables (as the application role is today) or a superuser.
* NOLOGIN group role `platform_admin_avatars_<first 16 hex of sha256(database name)>`: SELECT on `avatar_catalog`, INSERT and
  UPDATE by column only (no `id`, `owner_tenant_id`, timestamps; `slug` at creation only), SELECT/INSERT on the history and
  USAGE on its sequence, SELECT (code) on `service_plans`. `avatar_catalog` has ENABLE (not FORCE) RLS with policies for
  that group that allow only rows where `owner_tenant_id IS NULL`; table owners and superusers keep their normal bypass.
  Migration 000082 verified that migrations 000079–000081 grant no other non-owner role access to this table. Any future
  non-owner grant must ship with its own explicit permissive RLS policy.

## Provisioning (database owner; never in Git)

```sql
CREATE ROLE platform_admin_avatars_login LOGIN PASSWORD '<generated, not in Git>'
  NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT platform_admin_avatars_<hash> TO platform_admin_avatars_login;
ALTER ROLE platform_admin_avatars_login SET default_transaction_isolation = 'read committed';
```

Environment (flag stays `false` until the service starts cleanly with these):

```
LIVENTO_PLATFORM_ADMIN_AVATAR_ENABLED=true
LIVENTO_PLATFORM_ADMIN_AVATAR_DATABASE_URL=<login above; different from read/audit/settings/commands>
LIVENTO_PLATFORM_ADMIN_AVATAR_ASSET_HOSTS=cdn.example.com,images.example.com
```

Startup refuses (does not serve) when the role has any privilege beyond the above (`validateAvatarRole`), when its default
transaction isolation is not `read committed`, when the DSN is shared or when the host list is empty. The database trigger
also rejects active-to-hidden/retired status changes from a `REPEATABLE READ` or `SERIALIZABLE` transaction
(`AVATAR_READ_COMMITTED_REQUIRED`), because an advisory lock cannot refresh such a transaction's snapshot.

## Order, rollback

Merge API, back up, apply 000082 (additive), create the login and env (flag off), deploy platform-admin-service and check it
starts, then turn the flag on. Rollback: turn the flag off (instant, merchants unaffected). The down migration never refuses:
when history or `avatars`/`avatar-commands` audit evidence exists, it safely preserves the history, NOLOGIN group role and
extended audit-route CHECK, while revoking the avatar grants and removing the re-creatable catalog guards/RLS policies; it emits
a NOTICE. Reapply 000082 to restore those guards and grants. With no evidence, down fully removes the 000082 objects and
restores the prior audit-route CHECK. If the group still has a provisioned login member (or another dependency blocks it), down
also retains the group role and emits a NOTICE rather than failing; revoke the membership/dependency before removing it manually.
