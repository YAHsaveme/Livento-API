# Đo lường Studio và traffic website

Hai pipeline opt-in độc lập, mặc định tắt. Không SSH/deploy trong thay đổi này.

## Studio

- `ANALYTICS_PRODUCT_USAGE_ENABLED=false`: consent/events và producer Studio/realtime trả 503 `PRODUCT_USAGE_DISABLED`, không ghi. Web cần ẩn prompt khi nhận mã này.
- `ANALYTICS_PRODUCT_USAGE_SALT`: secret ngẫu nhiên riêng ≥32 ký tự, khác salt website/viewer và JWT; không đưa ra trình duyệt. HMAC-SHA256 có phân miền user/session. Hash vẫn là dữ liệu giả danh.
- `ANALYTICS_PRODUCT_USAGE_RETENTION_DAYS=90`: 1–365; ghi `expires_at` cho mỗi event, ClickHouse TTL xóa tự động. Thay đổi chỉ áp dụng event mới, không thay checksum migration hoặc tự kéo dài event cũ.
- `ANALYTICS_PRODUCT_USAGE_RATE_LIMIT_PER_MINUTE=60`: 1–600 request/phút/identity JWT, tối đa 20 event/batch, body 32 KiB. Redis dùng cấu hình `REDIS_*` hiện có, luôn fail-closed cho Studio. Consent tối đa 1 KiB. Đọc/ghi consent dùng chung limiter; khi 429 phải retry withdrawal, collector dừng ngay tại client.
- Analytics-service cần `DATABASE_URL` và cấu hình TLS Postgres hiện có, ClickHouse, Redis, JWT cùng issuer/audience/account-verification với auth-service. Khi dùng compose phải truyền các biến này vào analytics-service; không chỉ thêm `.env`.

Áp dụng Postgres `migrations/000088_studio_product_usage_consent.up.sql` bằng migrator/owner. Không backfill consent. Login runtime riêng, không owner/superuser/BYPASSRLS, chỉ cấp:

```sql
-- Thay analytics_runtime bằng login đã provision; không cấp reader admin quyền rộng.
GRANT USAGE ON SCHEMA public TO analytics_runtime;
GRANT SELECT, INSERT, UPDATE ON studio_product_usage_consents TO analytics_runtime;
GRANT EXECUTE ON FUNCTION studio_product_usage_consent_coverage() TO analytics_runtime;
GRANT SELECT(id,is_active) ON users TO analytics_runtime;
GRANT SELECT ON tenant_members TO analytics_runtime;
```

RLS consent dùng `app.current_user_id` trong transaction; membership dùng `app.current_tenant`. Hàm SECURITY DEFINER chỉ trả hai tổng đếm cố định, search_path khóa, PUBLIC không có EXECUTE. Owner migration cần sở hữu bảng để tổng đếm không bị RLS giới hạn.

ClickHouse migration mới `000013_product_usage_events.up.sql` chạy bằng migrator analytics-service (`ANALYTICS_MIGRATE_ONLY=true`, `ANALYTICS_MIGRATIONS_ENABLED=true`) trước bật collector. Runtime cần INSERT/SELECT bảng này, không quyền DDL. Không dùng Docker ClickHouse trong kiểm thử local của lô này; phải chạy migration/query thật trên môi trường staging được phê duyệt trước bật.

Contract:

```text
GET  /api/v1/analytics/product-usage/consent
POST /api/v1/analytics/product-usage/consent
     {"status":"granted"|"denied","policy_version":"1"}  (version mặc định "1")
     -> {"success":true,"data":{"status":...,"policy_version":"1","updated_at":...}}
POST /api/v1/workspaces/{tenantID}/analytics/product-usage/events
     {"events":[{"event_id":"UUID","event_type":"activity_heartbeat",
       "session_id":"UUID","route_key":"live-studio","device_class":"desktop",
       "occurred_at":"RFC3339"}]}
```

Cả ba request cần **Authorization: Bearer access-JWT**; không có consent cookie/token riêng. `productUsage.ts` snapshot Web b905c4e gửi consent bằng `fetch(credentials:include)` thiếu Bearer; cần chuyển sang authenticated API client trước bật prompt. Gửi events hiện đã dùng API client. Không chữa bằng chấp nhận cookie `granted` không xác thực. GET phải dùng để đồng bộ tài khoản/trình duyệt, không coi localStorage grant là quyền server.

Chỉ bốn event: `session_start`, `activity_heartbeat`, `screen_view`, `feature_use`; route theo allowlist collector; feature chỉ `project_create`, `live_prepare`; không nhận URL/nội dung form/email/tên/user_id từ body. Event quá 24h, quá tương lai 1 phút, trước mốc grant hiện hành bị từ chối. GPC/DNT ngừng ingestion. Chưa consent/rút consent trả 403, không ghi. Grant lặp giữ nguyên epoch; deny rồi grant lại tạo epoch mới. Consent row khóa trong lúc ghi: revoke đã trả thành công thì các request sau không thể ghi. Timeout kho trả 503, client không báo đã lưu thành công.

Dedup theo `(tenant_id,user_hash,event_id)`: khóa consent FOR UPDATE serialize cùng user qua nhiều replica; kiểm tra tồn tại trước INSERT. Khi timeout không rõ kết quả vẫn có thể có bản ghi vật lý trùng; mọi aggregate dùng nhóm event ID và payload nhận đầu tiên, không cộng trùng, kể cả retry đổi partition/tháng. Batch trùng ID khác payload bị từ chối; retry request ID đã tồn tại giữ bản đầu. `accepted` đếm event hợp lệ duy nhất trong request, gồm replay, không phải số row mới.

## Dashboard admin

Producer secret nội bộ hiện có bảo vệ `/internal/v1/platform-admin/analytics/studio` và `/realtime`. Dùng bridge admin hiện có; **không proxy `/internal/` ra public**. Cấu hình `LIVENTO_PLATFORM_ADMIN_ANALYTICS_INTERNAL_SECRET` ≥32 ký tự trùng ở hai service và base URL analytics admin hiện có.

- `users`, DAU/WAU/MAU và active-now đếm **cặp workspace-user đã consent**, theo heartbeat, không phải người duy nhất toàn nền tảng. DAU/WAU/MAU tính từ đầu ngày/tuần thứ Hai/tháng HCM đến `to`; có thể đọc trước `from`. TTL ngắn hơn cửa sổ sẽ làm thiếu lịch sử, không ngoại suy.
- Sessions là phiên trình duyệt Studio; `active_workspaces` là workspace có heartbeat. Top route/feature tối đa 8. Series bucket ngày/tuần/tháng/năm theo `Asia/Ho_Chi_Minh`.
- Active-now: heartbeat 120s; active_30m: 1800s. Nếu còn session chỉ có event khác, thiếu heartbeat, trả unknown vì chưa đủ coverage; không tự nhận coverage 100%. Không suy online từ đăng nhập hoặc screen-view.
- Thời gian hoạt động: cộng khoảng giữa heartbeat liền nhau ≤45s, không cộng khoảng offline, heartbeat đầu hoặc sau heartbeat cuối. Trung bình chỉ available nếu mọi session trong kỳ có heartbeat; thiếu coverage trả unknown. Đây là thời gian đo được theo collector hiển thị/hoạt động, không phải thời lượng live hoặc chứng minh chú ý của người dùng.
- Mỗi metric/ranking có `consent_coverage`: số account active hiện đã grant / toàn bộ account active hiện có, `as_of`, `scope=current_active_accounts`. Đây là snapshot **account**, khác population cặp workspace-user và không phải độ phủ lịch sử trong kỳ. Nguồn tổng lỗi/thiếu quyền trả unknown với cả hai số null; tuyệt đối không lấy mẫu events làm mẫu số.
- `funnel.project_create/live_prepare` là số thao tác product-usage; live_started/live_succeeded unknown `business_stream_source_not_joined`. Không coi live_prepare là đã live. Chưa nối nguồn stream nghiệp vụ, retention/cohort, geography, data-quality hoặc user-activity cá nhân; không tạo số giả. Không thu IP/geo để lấp chỗ trống.
- Producer tắt/thiếu: 503 rõ mã; nguồn chạy nhưng kỳ trống: metric null + unknown/no_data, series unknown/no_data; kỳ có dữ liệu nhưng một thao tác không xảy ra: available/0. Web admin cần đọc thêm metadata/fields mới nếu muốn hiển thị độ phủ, cửa hàng và phễu; API không thể tự thêm giao diện.

## Website (giữ nguyên, chỉ bật bằng cấu hình)

| Hệ thống làm | Chủ sản phẩm cấp/chốt |
|---|---|
| Migration ClickHouse 11–12, collector → API → report | Domain/site được đo, ai được xem |
| `ANALYTICS_WEB_TRAFFIC_ENABLED=true`, `ANALYTICS_WEB_TRAFFIC_TENANT_ID` tenant báo cáo thật, `ANALYTICS_WEB_TRAFFIC_SITE_ID` | Mục đích, thời hạn lưu, người phụ trách |
| Salt riêng `ANALYTICS_WEB_TRAFFIC_VISITOR_HASH_SALT` ≥32 ký tự; exact HTTPS `ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS` | Chính sách quyền riêng tư, nội dung consent, quy trình rút/xóa dữ liệu |
| `ANALYTICS_WEB_TRAFFIC_SECURE_COOKIE=true`, rate-limit fail-closed + Redis; kiểm tra cookie qua HTTPS | Nhà cung cấp/nơi lưu dữ liệu được chấp nhận |
| Next `LIVENTO_API_ORIGIN`, proxy và bridge admin + internal secret | Duyệt phạm vi đo; không mặc nhiên coi mẫu consent là toàn traffic |

Website cookie/consent độc lập, cờ Studio không bật website. Cấu hình mẫu localhost/secure=false chỉ dành development, không dùng production.

## Checklist bật và rollback

1. Chốt policy version "1", salt, TTL, scope/domain và nơi lưu; kiểm tra log không ghi body/token/PII. Provision quyền DB/TLS và Redis.
2. Áp dụng PG87 + CH13, kiểm tra quyền runtime, query thật và TTL trên staging. Chạy `scripts/test-product-usage-postgres.sh` với DSN database test đã migrate; script yêu cầu PASS, không nhận SKIP.
3. Kiểm tra nginx: `/api/v1/analytics/product-usage/` → analytics-service:8009; `/api/v1/workspaces/*/analytics/` → analytics-service:8009 (đã có). Website `/api/v1/analytics/web-traffic/` giữ nguyên. Kiểm tra cả proxy/gateway đang sử dụng, không chỉ template nginx trong repo.
4. Sửa consent Web gửi Bearer, GET sync choice, ẩn prompt khi disabled, phản hồi lỗi; admin hiển thị coverage/no_data/unknown đúng metadata. Smoke: 401, 403 chưa consent, grant → event → report, replay không tăng số, revoke → 403, gỡ membership → 403, Redis mất → 503.
5. Chỉ bật cờ Studio sau smoke; website bật riêng sau checklist tương ứng. Theo dõi 4xx/5xx, freshness và tỷ lệ consent, không suy tổng từ mẫu.
6. Rollback: tắt cờ Studio/website tương ứng, tắt prompt/collector; không đổi salt, không xóa consent (down PG87 giữ evidence). Giữ CH13 để xử lý/xóa theo TTL và yêu cầu chủ thể; không tự chạy down ClickHouse vì sẽ xóa events. Salt rotation/xóa user cần kế hoạch xóa hash cũ bằng mapping HMAC với salt đang giữ; hạn chế truy cập salt và backup.

Giới hạn kiểm thử local: PG thật + fake repository/driver và kiểm tra tĩnh migration ClickHouse; không xác nhận execution plan/cú pháp ClickHouse bằng server thật, nginx runtime, cookie/proxy hay production.
