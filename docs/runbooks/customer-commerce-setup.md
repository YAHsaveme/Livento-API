# Production setup: contact, AI support and payments

## 1. Apply the database migration

Apply `migrations/000018_customer_support_billing.up.sql` with the same controlled migration process used by the other Livento migrations.

## 2. Insert only approved plans

No price is invented or seeded. After LIVENTO approves a plan, insert it with a database administrator account. Example shape:

```sql
INSERT INTO service_plans
    (code, name, description, amount_vnd, billing_period_months, features,
     is_active, is_featured, checkout_enabled, sort_order)
VALUES
    ('approved_code', 'Approved name', 'Approved description', 0, 1,
     '["Approved feature"]'::jsonb, FALSE, FALSE, FALSE, 100);
```

Replace every value with approved commercial data. Set `amount_vnd >= 1000`, `is_active = TRUE` and `checkout_enabled = TRUE` only when the price, policy and payment account are ready.

## 3. Deploy the backend

Vercel serves the React frontend only. Deploy PostgreSQL, Redis, Nginx and Go services on the selected backend environment. `customer-service` listens on port `8012`; Nginx exposes it under `/api/v1/customer/` and `/api/v1/workspaces/{tenantID}/billing/`.

Required canonical URLs:

```dotenv
PUBLIC_WEB_URL=https://your-vercel-project.vercel.app
PUBLIC_API_URL=https://api.your-domain.com
ALLOWED_ORIGINS=https://your-vercel-project.vercel.app
```

Both payment URLs must be stable HTTPS endpoints. Update them when the custom domain is activated.

## 4. Configure customer notification

Set SMTP credentials and the real mailbox receiving sales/support requests:

```dotenv
SMTP_HOST=
SMTP_PORT=587
SMTP_USER=
SMTP_PASS=
SMTP_SENDER=
# Optional mailbox for customer replies; SMTP_SENDER remains the sender.
SMTP_REPLY_TO=
SUPPORT_NOTIFICATION_EMAIL=
```

An inquiry is persisted even if email delivery is temporarily unavailable.

## 5. Configure the AI assistant

The implemented adapter uses the OpenAI Responses API contract. Configure a server-side key and a model approved by LIVENTO:

```dotenv
SUPPORT_AI_API_URL=https://api.openai.com/v1/responses
SUPPORT_AI_API_KEY=
SUPPORT_AI_MODEL=
```

Without both key and model, chat remains available but returns an honest human-handoff response.

## 6. Configure MoMo

Obtain production merchant credentials from MoMo and keep them outside Git:

```dotenv
MOMO_ENDPOINT=<merchant-approved-create-endpoint>
MOMO_PARTNER_CODE=
MOMO_ACCESS_KEY=
MOMO_SECRET_KEY=
MOMO_PARTNER_NAME=<optional-operator-merchant-name>
MOMO_STORE_ID=<optional-operator-store-id>
MOMO_REQUEST_TYPE=<provider-approved-request-type>
```

New MoMo checkout requires an explicit merchant-approved endpoint, credentials, and provider-approved `MOMO_REQUEST_TYPE`. `MOMO_PARTNER_NAME` and `MOMO_STORE_ID` are optional operator values; leave them empty when unused. Existing signed callbacks do not require a checkout request type.

Register this IPN URL with MoMo:

```text
https://api.your-domain.com/api/v1/customer/payments/momo/ipn
```

## 7. Configure PayOS and the Live Credit that a plan delivers

PayOS is the second provider. Keep the credentials outside Git (server env file only):

```dotenv
PAYOS_ENDPOINT=<merchant-approved-api-endpoint>
PAYOS_CLIENT_ID=
PAYOS_API_KEY=
PAYOS_CHECKSUM_KEY=
USAGE_SERVICE_URL=http://usage-service:8008
LIVE_CREDIT_INTERNAL_SECRET=  # same value as usage-service
```

Register this webhook URL in the PayOS payment channel:

```text
https://api.your-domain.com/api/v1/customer/payments/payos/webhook
```

PayOS signs only the webhook `data` object (HMAC-SHA256 with the checksum key). The service accepts a payment only when the signed `data.code` is success, the order code, amount and currency match the stored order, and the PayOS lookup API confirms the full amount was received.

### Server-owned checkout capabilities

Credentials alone do not enable checkout. Both enable flags default to false. The backend owns provider availability, public labels and trusted checkout host suffixes; clients read them from `GET /api/v1/customer/payments/capabilities` in the existing `{success, data}` envelope. Keep these safe defaults until the account and public metadata are ready:

```dotenv
MOMO_ENABLED=false
PAYOS_ENABLED=false
PAYMENT_DEFAULT_PROVIDER=
PAYMENT_PROVIDER_PUBLIC_CONFIG=
```

> **Upgrade / rollout warning:** before deploying this build, retain the credentials and any endpoint overrides needed by issued or pending orders. PayOS retains the merchant API endpoint default https://api-merchant.payos.vn at startup and Compose for zero-new-env S1 upgrades. Explicit nonempty endpoint overrides remain authoritative. MoMo still requires an explicit endpoint. PAYOS_ENABLED=false disables new checkout only; retained PayOS credentials continue to support issued-link callbacks and reconciliation. Verify endpoint + retained credentials first, then deploy, then confirm the capability endpoint and reconciliation health before accepting new payments.
`PAYMENT_PROVIDER_PUBLIC_CONFIG` is a JSON object keyed by registered provider ID. Each entry supplies `display_label` and `checkout_host_suffixes`. When absent or whitespace-only, existing PAYOS_ENABLED=true installations inherit label PayOS, checkout suffix payos.vn and default provider payos (unless another default is explicit). Provider credentials are still required. This suffix describes checkout URLs, not the API endpoint. Public metadata is optional for existing S1 PayOS installations. Explicit `{}` deliberately disables capability metadata and blocks new checkout; it is not a ready-to-sell PayOS configuration. Explicit JSON is authoritative and receives no fallback; malformed JSON stops startup. MoMo has no fallback. For explicit metadata, replace every placeholder with operator-approved public values:

```json
{"<registered-provider-id>":{"display_label":"<approved-public-label>","checkout_host_suffixes":["<approved-checkout-host-suffix>"]}}
```

Suffixes are DNS hostnames only, without a scheme, path, port, wildcard or credentials; their final label must contain an ASCII letter. A suffix trusts that exact host and its subdomains. Obtain the narrowest approved suffixes for the merchant environment from the provider. They are public trust metadata, never secrets.

Checkout fails closed: a provider must have usable credentials, its explicit enable flag, a nonempty public label and valid host suffix metadata. Invalid public JSON/configuration prevents startup; invalid suffixes are discarded and cannot authorize checkout. `checkout_enabled` reports whether any provider is checkout-available. Set `PAYMENT_DEFAULT_PROVIDER` explicitly to a registered, checkout-available provider ID only when a default is wanted. With explicit metadata, an empty, unknown or unavailable default produces `default_provider: null`; there is no automatic fallback default. The blank-metadata S1 PayOS path selects payos when no default is specified. Checkout requests still require an explicit provider string.

Operator sequence before any real payment:

1. Configure the selected provider's merchant credentials and API endpoint, and register its callback above.
2. For existing S1 PayOS, leave `PAYMENT_PROVIDER_PUBLIC_CONFIG` blank or omitted to use the safe PayOS-only defaults. For MoMo or another approved provider, set explicit operator-approved public metadata for that provider ID. When using explicit JSON with PayOS too, include its approved metadata because no fallback is added.
3. Set `MOMO_ENABLED=true` and/or `PAYOS_ENABLED=true` only for the provider(s) approved for new checkout.
4. Optionally set `PAYMENT_DEFAULT_PROVIDER` to one available provider ID; otherwise leave it empty.
5. Apply the configuration and restart customer-service through the normal controlled process. Fetch `GET /api/v1/customer/payments/capabilities`; verify `data.version` is 1, `checkout_enabled`, each intended provider's `checkout_available`, label and suffixes, and the expected default (or null). Complete sandbox success/failure acceptance before a real payment.

Disabling a provider blocks new checkout. Same-provider pending idempotency replay remains available; changing providers on that key remains a conflict. Existing orders keep settling through signed callbacks and reconciliation with retained credentials. Disabling checkout or changing public metadata does not cancel old orders or alter settlement, subscription or credit-grant semantics.

### Credit per plan

A plan delivers Live Credit when `service_plans.live_credit_minutes` is set (NULL = no credit; no value is seeded). It is read **once, at checkout**, and frozen on the order (`credit_grant_ms`, `grant_key = order:<order id>`, `grant_reason`); editing the plan later never changes an order that already exists. Since migration 000095 the billing period, the plan snapshot, the entitlements and the catalog version that settlement copies onto the subscription are frozen on the order too (`frozen_period_unit`, `frozen_period_count`, `frozen_plan_snapshot`, `frozen_entitlements`, `plan_catalog_version`); an order created before 000095 (NULL snapshot) settles from the current plan row, as before. The plan code the order reports, and that the subscription and its entitlement counters use, is the frozen one. Checkout inserts the order only while the plan still has the price, credit, catalog version, kind and validity it read; if the plan changed in between, nothing is written and checkout reads the plan again once.

```sql
UPDATE service_plans SET live_credit_minutes = 60 WHERE code = 'approved_code';
```

### Settlement, retries and operations

* A successful payment settles the **order** exactly once (any earlier status: pending, expired, cancelled, failed). It then applies the subscription and queues the credit grant. Later events for the same order change nothing.
* A late payment (after expiry or cancellation) is still recorded and flagged `paid_after_expiry`.
* The worker retries pending grants with backoff (same key, same payload, so a retry after a timeout that actually committed is a replay). After `GrantMaxAttempts` the grant is `failed`; list them with `SELECT id, tenant_id, credit_grant_ms, credit_grant_attempts FROM payment_orders WHERE credit_grant_status = 'failed'`.
* Resume a failed grant (same key): `POST /internal/v1/payments/orders/{orderId}/retry-credit` with the `X-Livento-Internal-Secret` header and an `X-Livento-Operator` header naming who asks (not exposed by the gateway). The request is recorded in the append-only `payment_order_events` trail together with `settled`, `credit_granted` and `credit_grant_parked`.
* Subscription time accumulates: every settled order adds its purchased period from the later of the current expiry and now; the plan changes only when the order is the newest settled one (ties resolved by order id), and settlements of one tenant are serialized by an advisory lock.
* Known limitation (pre-existing): customer-service does not set `app.current_tenant`, so it must connect with a role that bypasses the payment row-level-security policies; the new workers inherit that. Hardening is tracked in module M7.
* Orders whose webhook never arrived are found by reconciliation (PayOS lookup) for `ReconcileWindow` (7 days).
* Rollback: the schema change is additive. Do not run `000054` down once PayOS orders or credit grants exist; roll the application back and repair forward.


Test success, cancellation, invalid signature, wrong amount, duplicate IPN and delayed IPN before enabling checkout.

## 7. Configure Vercel

Set these variables in Preview and Production, then redeploy:

```dotenv
VITE_LIVENTO_API_BASE_URL=https://api.your-domain.com/api/v1
VITE_LIVENTO_CONTACT_EMAIL=your-real-public-email@example.com
```

Do not set `VITE_LIVENTO_ENABLE_DEMO_AUTH` or `VITE_LIVENTO_ENABLE_DEMO_DATA` in production.

## Information LIVENTO must supply

1. Approved plan names, descriptions, VND prices, billing periods and features.
2. MoMo merchant production credentials and approved callback domains.
3. Real public support email, notification inbox and SMTP provider credentials.
4. AI provider API key and approved support model.
5. Legal company name, tax code, registered address, support hours, privacy policy owner and refund/cancellation policy.
6. Final frontend and API domain names.

## 8. Top-up packs (credit minutes without a plan)

A top-up is a `service_plans` row with `product_kind = 'topup'` (migration `000060`; four packs are seeded: `topup_30`,
`topup_60`, `topup_150`, `topup_300`). It uses the same checkout (`plan_code` = the pack code), the same payment
settlement and the same credit grant as a plan, with two differences:

* Settling it **never touches `customer_subscriptions`**: no subscription is created, and an existing plan keeps its code
  and its end date (`TestTopupSettlementGrantsCreditButNeverTouchesTheSubscription`).
* It is listed by `GET /api/v1/customer/topups`, never by `/plans` or `/plans/catalog`.

The table refuses a top-up that delivers no credit (`live_credit_minutes` must be > 0). To change a price or the minutes of
a pack, update the row; orders already created keep the credit frozen at checkout. To stop selling one, set
`is_active = FALSE` (or `checkout_enabled = FALSE`). Credit does not expire.
