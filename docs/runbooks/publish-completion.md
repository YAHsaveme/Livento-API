# Required account verification and customer completion

User decision 2026-10-21: verification is REQUIRED before using merchant features. No existing user is silently grandfathered into verified/consenting status.

## Contract
- New `/auth/register` body requires `legal_version=2026-10-21` in addition to email/password/full_name. The version records the unchanged Terms/Privacy snapshot published in this release. Future legal content edits must bump `pkg/accountpolicy.CurrentLegalVersion` and the Web version together.
- Login remains available and returns an access/refresh pair for the account setup flow. Merchant middleware rejects missing/false `email_verified` or an outdated `legal_version` with 403 ACCOUNT_VERIFICATION_REQUIRED. `/auth/me`, verification, consent, password/reset/logout remain reachable without passing merchant verification. Platform administrator identity is separate.
- Google login trusts only Google userinfo with verified_email=true; it still requires explicit current legal consent before merchant use.
- The verification code is HMAC hashed with a purpose+account+email binding, expires after10min, one-use, max5wrong guesses, resend60sec. SMTP failures are logged without address/code and the person can resend. Reset-password SMTP remains separate from email_outbox.
- Redis per-account login backoff shares the count across IPs/email casing: 5wrong guesses in a15min window, expiry bounded, success resets. Redis unavailable fails closed. Existing platform-admin login already caps its single operator account independently.
- Migrations083/084 are additive. Down preserves verification/consent/receipt evidence; up is replay-safe. Code rollback does not remove evidence.

## Email session terminal consumer
customer-service listens to four stream terminal topics in dedicated groups. New groups start at latest to avoid mailing all historical sessions. It reads the canonical tenant+session, not event payload. Unknown reason/quantity remains unknown, never0. The email worker flag controls delivery only. A stable id-only ledger (`session_email_receipts`) records intent in the same transaction as the outbox insertion, so different terminal events and replay after outbox retention cannot send another email. No SMTP runs in the Kafka transaction. DLQ/restart behavior uses the shared consumer. The code is covered by the disposable PG proof, not a claim of real-email delivery.

## Customer data
GET workspace billing/orders is paginated, tenant membership checked and no-store. Receipt is paid-only HTML attachment with escaped values, sandbox CSP, no-store and no external assets. It is NOT a VAT invoice and credit adjustments are NOT cash refunds. Account export contains only explicitly listed account fields/contact preferences/memberships/legal receipts; Workspace owners can also export paginated catalog products/variants/claims, saved SQL scripts and session summaries; the server rechecks owner membership for every page, excludes session metadata/credentials and returns an explicit cursor. The Web downloads all pages or reports an error without silently saving an incomplete file; a 50MiB browser guard routes larger requests to support. Source records can change while a multi-page export runs; it is not a transactional point-in-time backup. Media bytes, Runtime-only script artifacts and self-service erasure remain separate. Payment CSV escapes formula-leading cells.

## Rollout / rollback
Apply083/084 only after backup. Build/recreate ALL merchant-facing binaries that embed pkg/middleware.Auth and LoadJWTConfig, including realtime-gateway; changing only auth/customer leaves old binaries accepting unverified tokens. Coordinate API+Web rollout while no live session runs. Review the release package independently before production. Existing sessions with legacy claims must refresh/re-authenticate and complete setup. The only deployed production versions before this PR are API fa4698e/Web221b1ee/schema82; this document does not claim the branch is deployed.

Do not toggle avatar admin, change provider prices, rotate/delete production secrets, send test mail or make real payments as part of code-only validation. GPU TTS/LemonSlice are off until the user enables them. LiveKit has moved to a new project with ample quota; the former60/60 issue is not a current blocker; self-hosting is deferred.

## Validation
`scripts/test-platform-admin-postgres.sh` creates a separate disposable completion DB and requires every named completion proof to PASS, with no skip. Tests locally run on isolated127.0.0.1:55432, never the user's5432. Web `test:completion:browser` uses fake APIs/SMTP and checks registration → wrong/right code → first workspace on390/1280px. `test:visual:guided-facebook` includes this proof. Existing admin visual matrix remains unchanged.
