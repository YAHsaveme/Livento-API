# PR #144 local review handoff — 2026-11-04

Implementer: Codex CLI. Branch: fix/pr144-payos-s1-20261104.
Starting HEAD: 21d8cca64efc3fd30966b7c65873ce23d2df92e3 (clean worktree).
PR base object verified locally: 2f159f32b84da222762d8d6a4b042eafccf8aba3. Remote upstream was not queried; local main is a different revision.
This is a local draft PR description/review comment; it has not been posted.

## Result

Restore the PayOS merchant API default at service startup, root Compose, free-preview Compose and the Kubernetes ConfigMap. Explicit endpoint overrides remain authoritative; the PayOS constructor remains strict. PAYOS_ENABLED=false stops new checkout while credentials keep issued-link callbacks/reconciliation operational.

When PAYMENT_PROVIDER_PUBLIC_CONFIG is absent/blank and PAYOS_ENABLED=true, supply only PayOS public label and checkout suffix payos.vn; select payos if no default was specified. Actual availability still requires credentials. Explicit JSON (including {}) is never supplemented. Malformed JSON fails startup. MoMo stays disabled unless explicitly configured. No prices/products or credentials enter public metadata.

Return HTTP 409 / error.code PLAN_CHANGED after the existing single retry encounters another plan change. Message: “Thông tin gói vừa thay đổi. Vui lòng tải lại gói và thử thanh toán.” Existing snapshot insertion guard writes no unstable order. OpenAPI describes this response.

Web handoff: continue sending provider=payos for legacy checkout. New Web reads capabilities and uses the server-supplied suffix with exact-host/subdomain boundaries. On PLAN_CHANGED, display the server message, reload the plan catalog and request user confirmation before retrying payment. Never silently retry a changed price or substitute a provider. Preserve the same key for retrying an existing pending order; start a fresh key when replacing a failed/expired/cancelled order.

## Local evidence

- PASS: customer-service main/config, HTTP handler, usecase and repository package unit runs. PostgreSQL integration tests within repository SKIPPED (not a DB pass).
- PASS: regression matrix for absent/blank/explicit/malformed metadata; explicit flags and credentials; PayOS default selection; trusted checkout hostname boundaries; owner/tenant/membership/provider checks on pending replay even with new checkout disabled; failed/expired/cancelled replay rejection; existing unstable-plan no-order test.
- PASS: signed PayOS webhook/tampering and create-signature unit tests, run separately without socket transport.
- PASS: go vet ./cmd/customer-service/...
- PASS: go test ./pkg/contract ./pkg/migrationlint (OpenAPI YAML/contract tests and migration lint).
- PASS: root and free-preview docker compose config --quiet with --env-file NUL and synthetic placeholder values for required variables. No credentials/.env read; no containers started.
- PASS: git diff --check.
- BLOCKED/FAIL: full customer-service suite and race suite fail PayOS create/lookup HTTPS localhost tests with Windows socket access denied. Other customer-service packages pass race; this is not a complete race pass.
- FAIL: full workspace go test completed with exit 1; localhost transport tests outside customer-service also fail with socket access denied. No green workspace claim.
- BLOCKED: real PostgreSQL settlement/idempotency/exactly-once grant acceptance: no disposable LIVENTO_M3_TEST_DATABASE_URL supplied. Explicit verbose run confirmed skips.
- BLOCKED: PayOS sandbox E2E: no approved sandbox access used; no provider contacted and no charges created. Prior stakeholder production E2E is context, not evidence for this patch.
- BLOCKED: dedicated secrets scan tool unavailable. Changes contain only public defaults and synthetic test values; manual diff inspection is not a scanner pass.
- BLOCKED: immediate commits: git add/commit cannot create index.lock in shared Git metadata outside the permitted worktree. No new commit SHA exists. Do not interpret the working tree patch as committed.
- GitHub CI was not run/verified. Per coordinator context, account owner must resolve billing/spending restrictions and rerun jobs.

## Review and rollback boundary

No schema or payment protocol changes. Compare source against starting HEAD before accepting; retain existing owner/provider checks, callback signature verification plus provider lookup, settlement and grant ledger. Real PostgreSQL and sandbox acceptance remain required before approval. Do not push, merge or deploy from this handoff.

For an eventual authorized rollout, retain the previously deployed S1 image and Compose/config snapshot plus all existing credentials. If acceptance fails, restore that known-working S1 artifact/config, retaining payment orders, sequences, settlement/grant ledger and callback ingress. Do not roll back payment data or disable reconciliation for issued links. The PR starting HEAD is not a known-safe production rollback target because it contains the compatibility defects addressed here.