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
