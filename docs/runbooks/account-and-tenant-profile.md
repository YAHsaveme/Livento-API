# Account, business profile, tenant audit trail and Page disconnect (M2, API part)

Everything here is additive and has no feature flag: new endpoints, a new migration (`000057`, two new tables), and
two behaviour changes that only make existing flows stricter (see "Behaviour changes"). The Web pages come later,
behind `VITE_ACCOUNT_SETTINGS_ENABLED`.

## Endpoints
| Service | Route | Who |
|---|---|---|
| auth | `GET/PATCH /api/v1/auth/me` | the signed-in user (Bearer access token) |
| auth | `POST /api/v1/auth/me/password` | the signed-in user, current password required, 5/min/IP |
| tenant | `GET/PUT /api/v1/tenants/workspaces/{tenantID}/profile` | read: any member; write: owner/admin |
| tenant | `GET /api/v1/tenants/workspaces/{tenantID}/audit-events?limit=&before=` | owner/admin |
| connector | `DELETE .../platforms/{platform}/connections/{id}` | owner/admin; now `409 PAGE_IN_USE` while a session uses the Page |

## Behaviour changes
* `forgot-password` always answers 200 with the same body: lookup, OTP-store and mail failures are logged
  (`error_kind`), never returned, and the mail is sent off the request path (no timing difference between an
  existing and an unknown account: after the one account lookup the request ends, and OTP generation, storage and mail
  run detached). A deployment with a broken SMTP therefore looks healthy to the caller: watch the
  `forgot-password mail failed` log line (M5 moves this to the outbox with retries and an operator view).
* `reset-password`: the OTP is compared and deleted in ONE Redis step (a code works once, even under concurrent
  requests), wrong guesses are counted per code and the code is deleted after 5, and a successful reset signs the user
  out everywhere. Wrong, expired, used and locked codes all answer `401`.
* "Sign out everywhere" = Redis key `tokens_valid_after:<user id>` (TTL = refresh TTL + 1 h). `/refresh` refuses any
  refresh token issued before that instant (millisecond claim `iat_ms`; tokens issued before this release fall back to
  the second-precision `iat`). Access tokens stay valid until they expire (short TTL). If Redis is down, `/refresh`
  fails closed (500), and a password change or reset fails before the password is written. `/refresh` re-checks the
  cutoff AFTER issuing the new token and revokes it if the cutoff appeared meanwhile, so a refresh racing with a
  password change cannot mint a token that outlives the sign-out. The cutoff only moves forward (Redis script), is
  inclusive (a token issued in the same millisecond is refused), is set before AND after the password write, and
  `login` re-reads the password hash after minting, so a login that verified the old password while a reset landed
  is refused and its token revoked. The caller of `POST /me/password` waits 2 ms so its fresh session is strictly
  newer than the cutoff.
* `/refresh` gets a per-IP limit of 60/min.

## Data
* `tenant_profiles` (one row per tenant; created on first save): `legal_name`, `tax_id` (10 digits or 10-3), `phone`
  (Vietnamese, canonicalized to `0xxxxxxxxx` / `+84xxxxxxxxx`), `address`, `contact_email`, `logo_url` (unused until
  the Web needs uploads).
* `tenant_audit_events` is append-only (UPDATE, DELETE and TRUNCATE are refused by trigger) and has no FK to `tenants`,
  so it survives deleting a workspace. It stores field NAMES, never values (tax id and phone are personal data).
  Every action is written in the SAME transaction as the change (`profile.update`, `workspace.rename`,
  `member.add/role_update/remove`, `invitation.create/revoke/accept`, `ownership.transfer`, `platform.disconnect`): a
  change whose event cannot be written fails and rolls back, never the reverse. `invitation.create` stays in the trail
  even when the invitation mail then fails and the invitation is revoked.
* Both tables follow the `tenant_members` RLS convention (`app.current_tenant`), and every query also filters by
  `tenant_id`, so isolation does not depend on RLS: the services' database login may own the tables (and then RLS does
  not apply), exactly as for `tenant_members`.

## Page disconnect
A session in `preparing`, `ready`, `live`, `paused` or `ending` on the connection blocks the disconnect (`PAGE_IN_USE`).
`scheduled` and `draft` sessions do not block (they pick another connection or fail their own readiness check). The check
runs under the connection row lock; a session that starts afterwards sees the `disconnected` status. Reconnecting is the
normal OAuth flow and reactivates the same connection (token expiry is returned as `token_expires_at`).

## Deploy and rollback
Deploy auth-service, tenant-service, platform-connector-service together with migration `000057`. Redis needs nothing
new. Rolling back the services is safe at any time: the tables are unused by older code, and the old services ignore the
new Redis keys (an old auth-service would again accept refresh tokens issued before a password change, so do not roll
auth-service back after relying on sign-out-everywhere). Do not run `000057.down` in production: it drops the audit trail.

## Verification
`scripts/test-m2-postgres.sh` (disposable PostgreSQL): profile save + audit atomic, per-tenant isolation, append-only
trail, concurrent saves, Page-in-use guard. Auth and validation are covered by the Go unit tests.
