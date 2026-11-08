# Manual photo and video orders (Group 2)

A customer files an order (form + product photos) and is charged credit at submit (1 credit = 1000 VND, photo 5, video 49
per unit). The team makes the result by hand (ChatGPT / Google Flow), uploads it and delivers. Contracts:
`docs/openapi/customer-media-orders.openapi.yaml` (customer) and `docs/openapi/platform-admin-media-orders.openapi.yaml` (team).

## Where it runs

- customer-service owns the data (migration 000106) and both APIs: `/api/v1/workspaces/{tenantID}/media-orders` for customers and
  `/internal/v1/admin/media-orders` for the team (internal secret + operator token, same guards as the support commands).
- platform-admin-service serves the team UI at `/api/v1/platform-admin/media-orders` as an audited proxy (migration 000107 adds the
  access-log routes `media-orders` and `media-order-commands`).
- usage-service holds the credit wallet; customer-service calls `/internal/v1/credit-wallet/{consumptions,refunds}`.
- Files live in S3; the browser uploads and downloads directly with presigned URLs. Nothing passes through the API.

## Configuration (all optional; the feature is OFF by default)

| Variable | Service | Default | Meaning |
|---|---|---|---|
| `MEDIA_ORDERS_ENABLED` | customer-service | `false` | Switch. Off: routes answer 404 `MEDIA_ORDERS_DISABLED`, `GET .../config` answers `{enabled:false}`, no sweeper. |
| `MEDIA_ORDERS_S3_BUCKET` | customer-service | falls back to `S3_BUCKET` | Required when enabled. |
| `MEDIA_ORDERS_S3_PREFIX` | customer-service | `media-orders` | Key prefix: `<prefix>/<tenant>/<order or uploads>/<file>.<ext>`. |
| `MEDIA_ORDERS_RETENTION_DAYS` | customer-service | `30` | Files are deleted this many days after delivery, cancel or refund. |
| `MEDIA_ORDERS_SWEEP_INTERVAL` | customer-service | `1h` | Sweeper period. |
| `S3_REGION`, `S3_ENDPOINT`, `S3_PUBLIC_ENDPOINT`, `S3_ACCESS_KEY`, `S3_SECRET_KEY` | customer-service | same names as stream-service | Same style as studio media. Leave the keys empty to use the instance role. |
| `USAGE_SERVICE_URL`, `LIVE_CREDIT_INTERNAL_SECRET` | customer-service | existing | Required when enabled (the wallet). Startup fails loudly if enabled without them or without a bucket. |
| `LIVENTO_PLATFORM_ADMIN_MEDIA_ORDERS_SUBJECTS` | customer-service and platform-admin-service | empty | Operator uuids of the team (read and write). Each must also be in `LIVENTO_PLATFORM_ADMIN_SUBJECTS`. Empty: nobody can use the team routes. |

Fixed in code (product decisions): photo result jpg/png/webp up to 25 MB, video result mp4 up to 300 MB, customer photos jpg/png/webp up
to 10 MB, at most 10 photos per photo order and 5 per video order, quantity 1..50, one fix request per order within 7 days of delivery.

## Rollout order

1. Create the bucket and apply the CORS, lifecycle and IAM policies below.
2. Deploy migrations 000106 and 000107 (additive; old binaries ignore them).
3. Deploy customer-service, then platform-admin-service, with the feature still off.
4. Set the team grant on both services, set the bucket variables on customer-service, then `MEDIA_ORDERS_ENABLED=true`.
5. Smoke: file a 1-photo order, claim it, upload a result, deliver, download, cancel another new order and check the credit returned.

Rollback: set `MEDIA_ORDERS_ENABLED=false` (orders and files stay; refunds that were pending finish once it is switched back on).
Migration down keeps the tables when any order exists. Credit already charged is only returned by cancel or refund.

## Bucket settings

CORS (browser PUT and GET; replace the origin):

```json
[{"AllowedOrigins": ["https://app.example.com"], "AllowedMethods": ["PUT", "GET", "HEAD"],
  "AllowedHeaders": ["Content-Type"], "ExposeHeaders": ["ETag"], "MaxAgeSeconds": 3000}]
```

Block all public access. Lifecycle (a safety net behind the sweeper; the sweeper is the primary retention):

```json
{"Rules": [
  {"ID": "media-orders-retention", "Status": "Enabled", "Filter": {"Prefix": "media-orders/"}, "Expiration": {"Days": 45},
   "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 2}}
]}
```

Minimal IAM policy of the customer-service role (no secrets in the policy; use the role or a dedicated key):

```json
{"Version": "2012-10-17", "Statement": [
  {"Effect": "Allow", "Action": ["s3:PutObject", "s3:GetObject", "s3:DeleteObject"], "Resource": "arn:aws:s3:::BUCKET/media-orders/*"}
]}
```

`HeadObject` needs `s3:GetObject` (it is included). Presigned URLs are signed with the same identity, so they can only reach this prefix.

## Behaviour worth knowing

- Credit is charged before the order row exists and returned if the insert fails. The wallet key is `media-order:<order id>` (the
  order id derives from tenant + `Idempotency-Key`), so a retry with the same key never charges twice. If a refund after a failed
  insert also fails, the log has `media order charge could not be refunded` with the order id; the customer's retry completes the order.
- Cancel (only while `new`) and team refund mark the order first (`refund_state = pending`) and return the credit second. A pending
  refund is retried by the sweeper (`refund_state` becomes `done`). Look for `media order refund pending` in the log.
- Uploads that are never attached to an order are deleted after 24 hours. A presigned PUT cannot cap the size, so the server checks
  size and type with HEAD when the order is filed or the result is attached, and an invalid object is refused.
- Emails (outbox, Vietnamese): received, needs_info, delivered, fix decided. They respect `EMAIL_OUTBOX_ENABLED` like every system email.
- History (`media_order_events`) is append-only and keeps the operator uuid of every team action. The platform-admin access log
  records each team request before it is forwarded.
- RLS: customer routes set `app.current_tenant`; the team routes and the sweeper set `app.media_orders_scope = 'team'`.
