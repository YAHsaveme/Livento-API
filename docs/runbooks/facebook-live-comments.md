# Vận hành Facebook Live Comments

Ngày cập nhật: 2026-09-22

Kế hoạch và backlog hiện tại: [Facebook](../architecture/facebook-platform-integration-plan.vi.md).
Collector bên dưới dùng polling Graph; webhook receiver hiện lưu receipt nhưng chưa
project Page events vào comment pipeline. Không đánh đồng hai cơ chế hoặc dùng
webhook Instagram làm hợp đồng Facebook. Nguồn đã đọc ngày 21/09 nằm trong
[hồ sơ nguồn](../architecture/source-review-2026-09-21.vi.md).

Receiver đã tách từng entry/change/messaging/standby thành receipt riêng để xác
định tenant theo từng Page; không lưu toàn bộ batch dưới owner của Page đầu tiên.
Giới hạn local là 2 MiB/request và 1.000 updates/batch. Validate toàn batch trước
khi ghi; DB lỗi giữa batch trả lỗi để Meta retry, receipt đã xử lý được bỏ qua.
Dedupe canonical JSON độc lập với thứ tự key, thứ tự change và cách gom batch,
nhưng vẫn chứa event time/content; không hứa dedupe mọi biến thể upstream.
Receipt `processed` hiện chỉ có nghĩa đã giữ durable, chưa có projection sang AI.
Các receipt cũ trước thay đổi không tự được migrate/replay hay coi là đã project.
Xem [chuẩn bị App/Page](facebook-app-page-setup.vi.md) cho callback và canary.

## Mục tiêu

Platform connector đọc bình luận từ Graph API bằng Page access token và LiveVideo
ID đã thuộc đúng phiên Livento. Worker không nhận `tenant_id`, `session_id`, Page
ID hoặc LiveVideo ID từ callback/browser nên không thể tự chọn workspace đích.

## Cổng trước khi bật

1. Meta App đã qua App Review cho đúng Page permission mà chức năng thực sự dùng.
2. `FACEBOOK_APP_ID`, `FACEBOOK_APP_SECRET` và một
   `FACEBOOK_GRAPH_API_VERSION=vN.N` còn được Meta hỗ trợ nằm trong secret manager.
3. `PLATFORM_TOKEN_ENCRYPTION_KEY` hợp lệ; owner kết nối lại Facebook để Livento
   lưu Page token mã hóa cho đúng Page.
4. Migration 000029 và durable comment inbox/dispatcher đã chạy.
5. Phiên Facebook có `platform_connection_id`, `platform_account_id` và
   `external_session_id` là exact LiveVideo ID.
6. Rehearsal bằng Page/test user được Meta cho phép đã hoàn tất ở staging.

Không bật collector chỉ vì OAuth đăng nhập thành công. OAuth, quyền đọc Page và
quyền truy cập LiveVideo comments là các cổng riêng.

## Cấu hình

```dotenv
FACEBOOK_COMMENT_COLLECTOR_ENABLED=true
FACEBOOK_COMMENT_APP_REVIEW_APPROVED=true
FACEBOOK_COMMENT_COLLECTOR_SCAN_INTERVAL=3s
FACEBOOK_COMMENT_COLLECTOR_LEASE_DURATION=5m
FACEBOOK_COMMENT_COLLECTOR_REFRESH_BEFORE=5m
FACEBOOK_COMMENT_COLLECTOR_INITIAL_HISTORY_GRACE=10s
FACEBOOK_COMMENT_COLLECTOR_MIN_BACKOFF=3s
FACEBOOK_COMMENT_COLLECTOR_MAX_BACKOFF=5m
FACEBOOK_COMMENT_COLLECTOR_BINDING_SCAN_LIMIT=100
FACEBOOK_COMMENT_COLLECTOR_BATCH_SIZE=20
```

Để `FACEBOOK_GRAPH_API_BASE_URL` rỗng. Backend tự tạo URL chính thức từ
`FACEBOOK_GRAPH_API_VERSION`; production từ chối host hoặc path khác. Worker ID có
thể để rỗng để mỗi replica tự sinh ID duy nhất.

## Cách hoạt động

1. Sweep chỉ chọn phiên Facebook ở `preparing`, `ready`, `live` hoặc `paused`, có
   connection active và exact LiveVideo ID.
2. Binding mới lấy tối đa 10 giây history grace để tránh mất comment ngay lúc
   chuyển trạng thái; comment cũ hơn bị bỏ nhưng cursor vẫn tiến.
3. Replica claim một binding bằng lease và `SKIP LOCKED`.
4. Graph API nhận Page token trong Authorization header, không trong query/log.
5. Bình luận hợp lệ được ghi vào canonical durable inbox bằng idempotency key
   `facebook:{liveVideoID}:{commentID}` rồi mới qua moderation và AI.
6. Cursor chỉ được cập nhật sau khi toàn bộ trang đã ingest thành công.

## Trạng thái và xử lý sự cố

| Binding state | Ý nghĩa | Hành động |
|---|---|---|
| `active` | Sweep gần nhất thành công | Theo dõi latency và cursor |
| `backoff` | Graph API/network/quota lỗi tạm thời | Kiểm tra HTTP status, quota; không giảm backoff tùy tiện |
| `auth_required` | Token/quyền Page không hợp lệ | Owner kết nối lại Facebook; không sửa DB bằng tay |
| `ended` | Phiên không còn tồn tại hoặc thiếu exact LiveVideo ID | Sửa phiên/tạo phiên mới với đúng ID |

`/healthz` chỉ cho biết process còn sống. `/readyz` trả 503 nếu worker bật nhưng
không chạy hoặc sweep database mất sức khỏe. Lỗi riêng của một binding được cô lập
bằng `backoff`/`auth_required` và không làm dừng toàn service.

## Rehearsal bắt buộc

- Bình luận mới vào đúng tenant/session; cùng Page nhưng phiên khác không nhận.
- Comment cũ hơn history grace không vào inbox.
- Restart/multi-replica không tạo duplicate và tiếp tục từ cursor.
- 401/403 hoặc Graph error code 190/10/200 chuyển `auth_required`.
- 429 tôn trọng `Retry-After` và backoff có giới hạn.
- Dừng/xóa phiên làm binding ngừng claim.
- Token, comment raw và provider error message không xuất hiện trong log.

Sau rehearsal, quan sát trạng thái Studio theo chuỗi “Tài khoản → Đúng phiên →
Bình luận → KOL AI” trước khi cho phép KOL tự trả lời.

## Nguồn chính thức

- [Meta Facebook API workspace](https://www.postman.com/meta/facebook/overview)
- [Meta App Review](https://developers.facebook.com/docs/app-review/)
- [Meta Graph API Webhooks](https://developers.facebook.com/docs/graph-api/webhooks/)
- [Facebook Live comments/reactions: polling và SSE](https://developers.facebook.com/documentation/live-video-api/interact-with-viewers)
- [Webhooks for Pages: feed, permissions và subscribed_apps](https://developers.facebook.com/docs/graph-api/webhooks/getting-started/webhooks-for-pages)
