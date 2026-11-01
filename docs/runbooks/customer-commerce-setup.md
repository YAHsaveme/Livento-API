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
MOMO_ENDPOINT=https://payment.momo.vn/v2/gateway/api/create
MOMO_PARTNER_CODE=
MOMO_ACCESS_KEY=
MOMO_SECRET_KEY=
MOMO_PARTNER_NAME=LIVENTO
MOMO_STORE_ID=LIVENTO
```

Register this IPN URL with MoMo:

```text
https://api.your-domain.com/api/v1/customer/payments/momo/ipn
```

## 7. Configure PayOS and the Live Credit that a plan delivers

PayOS is the second provider. Keep the credentials outside Git (server env file only):

```dotenv
PAYOS_ENABLED=true            # false = no NEW checkout; webhooks/reconciliation keep settling issued links
PAYOS_ENDPOINT=https://api-merchant.payos.vn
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
