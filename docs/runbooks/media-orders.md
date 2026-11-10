# Manual photo and video orders (Group 2)

A customer files an order (form + product photos) and is charged units at submit: N photos take N photo units (lượt tạo ảnh), M videos take M video units (lượt tạo video);
the two balances never convert into each other and an order can only be placed while the matching balance is enough. The team makes the result by hand (ChatGPT / Google Flow), uploads it and delivers. Contracts:
`docs/openapi/customer-media-orders.openapi.yaml` (customer) and `docs/openapi/platform-admin-media-orders.openapi.yaml` (team).

## Where it runs

- customer-service owns the data (migration 000106) and both APIs: `/api/v1/workspaces/{tenantID}/media-orders` for customers and
  `/internal/v1/admin/media-orders` for the team (internal secret + operator token, same guards as the support commands).
- platform-admin-service serves the team UI at `/api/v1/platform-admin/media-orders` as an audited proxy (migration 000107 adds the
  access-log routes `media-orders` and `media-order-commands`).
- usage-service holds the unit wallet (photo and video balances); customer-service calls `/internal/v1/unit-wallet/{consumptions,refunds}` with the order type as `unit_kind`.
- Files live in S3; the browser uploads and downloads directly with presigned URLs. Nothing passes through the API.

## Configuration (all optional; the feature is OFF by default)

| Variable | Service | Default | Meaning |
|---|---|---|---|
| `MEDIA_ORDERS_ENABLED` | customer-service | `false` | Switch. Off: routes answer 404 `MEDIA_ORDERS_DISABLED`, `GET .../config` answers `{enabled:false}`, no sweeper. |
| `MEDIA_ORDERS_TEAM_NOTIFY_ENABLED` | customer-service | `false` | Switch for the internal email on a new order, a customer answer to a needs-info order and a new fix request. Needs the list below; no valid list = nothing is sent. Never fails an order. |
| `MEDIA_ORDERS_TEAM_NOTIFY_EMAILS` | customer-service | empty | Comma-separated bare addresses, at most 5. One bad entry disables the feature (logged). |
| `MEDIA_ORDERS_TEAM_NOTIFY_ADMIN_URL` | customer-service | empty | Optional https link of the admin queue shown as a button; omitted when empty. |
| `MEDIA_ORDERS_S3_BUCKET` | customer-service | falls back to `S3_BUCKET` | Required when enabled. |
| `MEDIA_ORDERS_S3_PREFIX` | customer-service | `media-orders` | Key prefix: `<prefix>/pending/<tenant>/...` for uploads and `<prefix>/final/<tenant>/<order>/...` for accepted objects. |
| `MEDIA_ORDERS_RETENTION_DAYS` | customer-service | `30` | Files are deleted this many days after delivery, cancel or refund. |
| `MEDIA_ORDERS_SWEEP_INTERVAL` | customer-service | `1h` | Sweeper period (also the pace of refund retries and intent reconciliation). |
| `S3_REGION`, `S3_ENDPOINT`, `S3_PUBLIC_ENDPOINT`, `S3_ACCESS_KEY`, `S3_SECRET_KEY` | customer-service | same names as stream-service | Same style as studio media. Leave the keys empty to use the instance role. |
| `USAGE_SERVICE_URL`, `LIVE_CREDIT_INTERNAL_SECRET` | customer-service | existing | Required when enabled (the wallet). Startup fails loudly if enabled without them or without a bucket. |
| `LIVENTO_PLATFORM_ADMIN_MEDIA_ORDERS_SUBJECTS` | customer-service and platform-admin-service | empty | Operator uuids of the team (read and write). Each must also be in `LIVENTO_PLATFORM_ADMIN_SUBJECTS`. Empty: nobody can use the team routes. |

Fixed in code (product decisions): photo result jpg/png/webp up to 25 MB, video result mp4 up to 300 MB, customer photos jpg/png/webp up
to 10 MB, at most 10 photos per photo order and 5 per video order, quantity 1..50, one fix request per order within 7 days of delivery.

## Rollout order

1. Create the bucket and apply the CORS, lifecycle and IAM policies below.
2. Deploy migrations 000106 to 000109 (additive; old binaries ignore them). 000109 adds the wallet fence table (usage-service); 000110 turns the credit schema into the photo/video unit schema (apply it before the first order: it refuses when credit-era orders or attempts exist).
3. Deploy usage-service (wallet fence: a refund of a missing consumption closes that key, a later consume answers 409 `UNIT_CONSUMPTION_FENCED`), then customer-service and platform-admin-service, with the feature still off.
4. Set the team grant on both services, set the bucket variables on customer-service, then `MEDIA_ORDERS_ENABLED=true`.
5. Smoke: file a 1-photo order, claim it, upload a result, deliver, download, cancel another new order and check the units returned to the same kind.

Rollback: set `MEDIA_ORDERS_ENABLED=false` (orders and files stay; refunds that were pending finish once it is switched back on).
Migration down keeps the tables when any order exists. Credit already charged is only returned by cancel or refund.

## Bucket settings

CORS (browser PUT and GET; replace the origin):

```json
[{"AllowedOrigins": ["https://app.example.com"], "AllowedMethods": ["PUT", "GET", "HEAD"],
  "AllowedHeaders": ["Content-Type"], "ExposeHeaders": ["ETag"], "MaxAgeSeconds": 3000}]
```

Block all public access. Two prefixes, two different rules:

- `media-orders/pending/` holds uploads the browser wrote with a presigned PUT and that no order accepted yet. They are short
  lived by nature, so the bucket may expire this prefix by age (2 to 7 days). The application also deletes unattached uploads
  after 24 hours.
- `media-orders/final/` holds accepted objects (the server-side sealed copies). Put NO age-based expiry on it: retention there is
  the application sweeper's job (`MEDIA_ORDERS_RETENTION_DAYS` = 30 days after delivery, cancel or refund, and a fix acceptance
  inside that window cancels the deletion). An age rule would delete files of orders the sweeper still protects (an order under
  redo, or one delivered long ago that was refunded late).

```json
{"Rules": [
  {"ID": "media-orders-pending-uploads", "Status": "Enabled", "Filter": {"Prefix": "media-orders/pending/"}, "Expiration": {"Days": 7}},
  {"ID": "abort-incomplete-multipart", "Status": "Enabled", "Filter": {"Prefix": ""}, "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 2}}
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

- Money: a durable intent row (`media_order_intents`) is written before the wallet is called. Wallet key
  `media-order:<order id>:<attempt>`; the order id derives from tenant + `Idempotency-Key`. The order, its files and the intent's
  completion commit in one transaction. If the order cannot be saved the charge is refunded (key `media-order-refund:<id>:<attempt>`)
  and the attempt is closed; a retry with the same key opens attempt+1 with a new wallet key and charges again. An ambiguous commit
  error is not refunded before the order is looked up. An unfinished attempt (a crash between the wallet and the order) older than
  10 minutes is reconciled by the sweeper: order exists -> completed, otherwise refund (idempotent) -> refunded. Log lines to watch:
  `media order refund pending`, `media order intent refund pending`, `media order state unknown`.
- Cancel (only while `new`) and team refund mark the order first (`refund_state = pending`) and return the credit second; the
  sweeper retries pending refunds.
- Uploads are sealed: the browser's presigned PUT (10 minutes, Content-Type and Content-Length signed) is replayable until it expires,
  so at submit / attach the server checks the object (HEAD), copies it server side to a destination only that operation knows
  (`final/<tenant>/<order>/in|out/<file>-<random>.<ext>`), checks the copy again and stores only the copy's key and ETag, by a
  conditional update that exactly one operation wins. A losing or failed operation deletes only the copy it created (never one a
  file row references). The upload object is deleted after the commit; if that fails, the `pending/` expiry above removes it.
  Every delete is guarded: the key must sit under `<prefix>/pending|final/<tenant>/` and, for a file of an order, contain the order id.
- Redo: a result attached while the order is `redo_in_progress` is hidden from the customer (and not downloadable by them) until the
  next delivery. A needs-info reply during a redo returns the order to `redo_in_progress`.
- Sweeper: for each file, one transaction takes the order's row lock (the lock a fix acceptance takes), re-checks why the file was
  proposed, deletes the object and records it; a failing delete rolls the transaction back and the batch continues. Unattached
  uploads (customer photos and team result uploads alike) older than 24 hours are removed.
- Locks: one advisory lock per order (hash of tenant + idempotency key) is taken by the order insert, by the compensation of a
  failed submit and by the sweeper's intent reconciliation. A refund therefore re-reads the attempt and looks the order up again
  under the lock, a closed attempt can no longer consume or commit, and a slow worker simply opens attempt+1.
- Emails (outbox, Vietnamese): received, needs_info, delivered, fix decided. They respect `EMAIL_OUTBOX_ENABLED` like every system email.
- History (`media_order_events`) is append-only (UPDATE, DELETE and TRUNCATE are refused) and keeps the operator uuid of every team
  action. The platform-admin access log records each team request before it is forwarded.
- RLS: customer routes set `app.current_tenant`; the team routes and the sweeper set `app.media_orders_scope = 'team'`.
- Wallet fences (`unit_wallet_fences`, usage-service): a refund sent with `fence_if_missing` (only the media-order compensation
  sends it) for a consumption that does not exist yet closes that key for good. Fences are kept INDEFINITELY, because deleting them
  by age would let a very late worker consume a key whose attempt was already closed. One row per tenant and key, a few hundred
  bytes each, written only when an attempt is closed before it consumed, so growth is slow; watch
  `SELECT count(*) FROM unit_wallet_fences` and its table size. The 000110 rollback refuses while any fence exists.
