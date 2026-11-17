# Nghiệm thu Facebook Live có kiểm soát (P0-FB-011, Path A)

Ngày cập nhật: 2026-10-01

Đây là gói chuẩn bị, không phải giấy phép thực hiện. Mọi thao tác Meta, OBS,
triển khai môi trường và quyết định merge thuộc Main Management (Report #45 §6).
Thiết kế gốc: Report #45 §4 (`livento-product-spec/05-agent-reports/45_…`).
Vận hành collector: [Facebook Live Comments](facebook-live-comments.md); chuẩn bị
App/Page: [Meta App và Page thử nghiệm](facebook-app-page-setup-vi.md).

## Tiêu chí và nhãn

Tiêu chí 011: một bình luận thật từ người xem bên ngoài trên Live hiện tại trở
thành đúng một canonical inbox event, giữ nguyên thời gian và đủ binding bốn
phần (tenant, session, platform, Page).

Bằng chứng mang nhãn "P0-FB-011 controlled-Live integration evidence". Không
dùng làm bằng chứng hoàn tất P0-FB-012, VAL-FACEBOOK-001, VAL-E2E-COMMENT-001,
hay media/C-MEDIA-001/P0-FB-010. OBS chỉ là nguồn media thử nghiệm do operator
chạy ngoài Livento.

## Kiểm tra local đã chạy (không dùng Meta)

| Kiểm tra | Kết quả | Bằng chứng |
|---|---|---|
| C1: Facebook `/start` cần binding P0-FB-009 `bound`/`published` khớp Live, connection, Page và connection `active` chưa hết hạn | `202 preparing`; thiếu binding `409 FACEBOOK_LIVE_BINDING_REQUIRED`; connection thu hồi `403 PLATFORM_BINDING_FORBIDDEN`; binding đang bị 009 khóa `409 FACEBOOK_LIVE_BINDING_BUSY` (thử lại) | `TestFacebook012StartReadyGoLiveAndLockContention`, `TestFacebook012StartVersusBindingWriterNeverDeadlocks` (20 vòng tranh chấp khóa ngược chiều, không deadlock) |
| C2: `go-live` Facebook không ghi đè Live ID | ID từ client `403`; không có ID `409 MEDIA_CAPABILITY_REQUIRED`; `external_session_id` giữ nguyên; TikTok không đổi | `TestFacebookGoLiveCannotReplaceBindingOrClaimMedia`, `TestTikTokGoLiveStillRecordsExternalSessionID` |
| Collector nhận session sau `/start` | Lúc `scheduled`: 0 binding; sau `/start`: đúng 1 `platform_live_comment_bindings` với `external_live_id` = Live của 009, đúng connection/Page; sau `go-live` giả mạo vẫn đúng 1 binding đó | `TestFacebook012StartMakesBoundLiveCollectorEligible` (collector của main; điều kiện eligibility trùng `36b46ff`, 011 chỉ thêm reset lease) |
| Bình luận không có `from` (Report #45 §4.4) | Chạy trên đúng `36b46ff` ngày 2026-10-01 bằng test tạm (không commit): comment thiếu `from` hoặc `from: {}` được parser giữ, normalize với `user_id` rỗng, thời gian bằng `created_time`, metadata giữ chuỗi gốc `+0000`. `TestPostgresFacebookCommentIntake…` của 011 lưu canonical với `UserID` rỗng; `author_id` cho phép NULL | Người xem ẩn `from` không rơi vào `canonical_ingestion_failed` |
| Callback runtime nội bộ | Từ chối cuối cùng `409`; `runtime-ready` gặp binding bận nhận `503` + `Retry-After` để broker giao lại; `runtime-failed` không khóa binding nên không bị writer 009 chặn | `TestRuntimeCallbacksDoNotAcknowledgeInvalidFacebookBinding`, `TestFacebook012RuntimeFailureIsNotFencedByBindingWriters` |

Lệnh tái lập dùng PostgreSQL loopback dùng một lần:
`LIVENTO_STREAM_TEST_DATABASE_URL=postgres://…@127.0.0.1:<port>/livento_p0_fb_012_test go test -p 1 -race -count=1 ./cmd/stream-service/... ./cmd/platform-connector-service/...`.

## E1 — provenance build

| Thành phần | Nguồn | Ghi chú |
|---|---|---|
| `platform-connector-service` | 011 `36b46ffce9ab15c3875fd81690ebdff4c802466a` | Không import `pkg/executioncontract`, gói duy nhất trong `pkg/` mà FIND-1 thay đổi. 012 không đổi mã non-test của module này |
| `stream-service` | Ứng viên 012 `2d48cdd` (chứa `bdd91c5`, gồm C1+C2+C3 và giới hạn khóa binding cho `preparing`/`ready`/`live`) | Nếu review buộc sửa, ghi SHA chính xác cuối cùng và chạy lại gate |
| `auth-service`, `tenant-service`, `ai-host-service` | main `bdd91c5` | Thêm `ai-connector-service` nếu chọn topology (i) |

Migration chạy bằng golang-migrate thật trên DB mới tạo, theo đúng thứ tự
`000001→000041` (main) → `000042` (từ `36b46ff`) → `000043` (từ ứng viên 012).
Không dùng DB đã có `000043` mà thiếu `000042`: golang-migrate không áp ngược
version thấp hơn.

| File | sha256 |
|---|---|
| `000042_facebook_comment_quarantine.up.sql` | `e34d8fe8ce45e61cb97faf526671e17d58cdc3052289ec134e31358b70da1931` |
| `000042_facebook_comment_quarantine.down.sql` | `891b5f656d36e761d6ed5bdbe7a8dcadffcde1591c4d810ec3f9eadb24e0060a` |
| `000043_facebook_session_binding_persistence.up.sql` | `bbe9780dde2ae13022419636590fca5d3863c208e57191b86735ead6fd579eb1` |
| `000043_facebook_session_binding_persistence.down.sql` | `a8dac87f11601aec2dc15e6fd5c47bfef2b194c77c68658c370032490b7f00d9` |

Hash tính trên blob Git, line ending theo repository. Ghi lại hash của file thực
sự được migrate và `SELECT version, dirty FROM schema_migrations` (mong đợi `43`, `false`).

## Cấu hình môi trường (lưu bản đã che)

- `platform-connector-service`:
  - `FACEBOOK_GRAPH_API_VERSION`: cần Meta xác minh; v26.0 quan sát ngày 2026-09-21.
  - `FACEBOOK_APP_ID`, `FACEBOOK_APP_SECRET`: chỉ lấy từ secret store, không ghi vào Git hay log.
  - `FACEBOOK_COMMENT_ACCESS_MODE=development_test` và `FACEBOOK_LIVE_ACCESS_MODE=development_test`.
  - `FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST` và `FACEBOOK_LIVE_DEVELOPMENT_TEST_ALLOWLIST`: đúng bộ `{tenant_id, connection_id, page_id, app_id, environment}`. Allowlist cần connection ID, nên chỉ đặt và restart sau bước OAuth.
  - `FACEBOOK_COMMENT_APP_REVIEW_APPROVED=false`, `FACEBOOK_LIVE_APP_REVIEW_APPROVED=false`.
  - `FACEBOOK_COMMENT_COLLECTOR_ENABLED=true`.
  - `FACEBOOK_LIVE_RTMP_ENABLED=false`: egress Livento tắt.
  - `FACEBOOK_COMMENT_COLLECTOR_INITIAL_HISTORY_GRACE`: mặc định 10 giây.
- `stream-service`: `STREAM_PREPARATION_TIMEOUT`, mặc định 10 phút. Session P0 ở `preparing` đến khi có merchant binding hoặc hết hạn. Kịch bản đã duyệt từ `draft` được gắn ngay khi avatar `active`, nên thường không chờ đến timeout; kịch bản chưa duyệt đủ vẫn chờ như cũ.
- `stream-service`: `STREAM_READY_TIMEOUT`, mặc định 20 phút (0 = tắt). Session `ready` mà chưa `go-live` quá hạn bị chuyển `failed` (`ready_timeout`), Runtime bị dừng và egress đến Facebook được dọn; một session bị bỏ quên ở `ready` giữ egress chạy liên tục.
- Topology, cần quyết định trước (Report #45 §6-6):
  - (i) chạy ai-connector với Runtime thật;
  - (ii) không triển khai ai-connector. Prepare event không được tiêu thụ, session ở `preparing` đến timeout, có thể kéo dài timeout chỉ trong môi trường dev.

  Không chạy ai-connector thiếu Runtime: `runtime-failed` sẽ đóng session ngay.
- Kafka không bắt buộc: intake inbox không phụ thuộc dispatch.

## Thao tác bên ngoài cần phê duyệt riêng

Chưa chạy Live thật. Chỉ bắt đầu khi đã có **cả** tài khoản Page dev (admin Page
thử nghiệm, tài khoản ≥ 60 ngày, Page ≥ 100 người theo dõi) **và** tài khoản người
xem bên ngoài, đồng thời Main Management đã phê duyệt môi trường dev cô lập.
Thiếu một điều kiện thì báo Anh/người phụ trách, không chạy và không ghi nghiệm thu.

1. **Meta app ở Development mode** (spike `2357797881657167` hoặc app mới). Operator có app role và là admin của một Page thử nghiệm riêng, không phải Page của merchant. Page phải đạt điều kiện go-live ở mục "Dữ kiện cần Meta xác minh".
2. **Quyền** hiển thị trong `/me/permissions`:
   - `pages_show_list`;
   - `pages_read_user_content` (comment);
   - `pages_read_engagement`, `pages_manage_posts`, `publish_video` (Live).

   Tên và trạng thái deprecate cần Meta xác minh.
3. **OAuth redirect URI HTTPS** của môi trường dev. Kết nối Page qua luồng P0-FB-004 hiện có.
4. **Một người xem thật** dùng tài khoản Facebook khác operator và thiết bị khác. Bình luận chứa marker duy nhất `LIVENTO-011-<uuid8>`.
5. **OBS** với `secure_stream_url` của đúng Live ID, cảnh trung tính. Key lấy qua công cụ Meta (Graph Explorer `GET /{live-id}?fields=secure_stream_url` bằng Page token, hoặc Live Producer nếu Live API hiện ở đó). Vault Livento không bao giờ trả key.

## Quy trình Path A

Base URL gateway là `/api/v1/workspaces/{t}`. Route 009 thuộc
`platform-connector-service`. Mỗi bước ghi HTTP status, request ID và thời gian UTC.

| # | Thao tác | Kỳ vọng |
|---|---|---|
| 1 | Owner đăng nhập, kết nối Page qua OAuth, xác nhận connection `active`. Đặt allowlist, restart `platform-connector-service` | Connection `active`, đúng Page |
| 2 | `POST /streams/` với `platform=facebook`, `platform_connection_id`, `platform_account_id` = Page ID, `auto_start=false` | `201`, status `draft`/`scheduled`; `stream_session_status_events` có dòng `reason = facebook_session_provisioned` |
| 2a | Soạn và duyệt kịch bản ngay ở `draft`/`scheduled`, chưa có avatar (script-first): `POST /ai-runtime/sessions/{s}/merchant-preparation`, rồi `POST …/merchant-preparation/generate` hoặc `PUT …/drafts`, `POST …/submit`, `POST …/approve` cho mọi sản phẩm. Kiểm tra trước khi kết nối: `GET /ai-runtime/sessions/{s}/prepare-check` (không ghi gì, không tốn credit) | Script set `APPROVED` cho mọi sản phẩm; stream vẫn `draft`/`scheduled`, chưa có dòng `ai_runtime_sessions`; `prepare-check` `ok=true`. Stream đã `ended`/`canceled`/`failed` thì tạo/soạn lại bị `409 AI_RUNTIME_INVALID_STATE` |
| 3 | `POST /platforms/facebook/sessions/{s}/live/binding` với `{platform_connection_id, page_id, title}`, không gửi `existing_live_id` | `201`, `state=bound`. `GET /streams/{s}/` có `external_session_id = L` |
| 4 | `POST /streams/{s}/start` (C1) | `202`, status `preparing`. Report #45 ghi `200`, route thực tế trả `202`. `GET /streams/{s}/readiness`: `platform.live_bound=true`, `media_ready=false`, `viewer_ready=false`, blockers có `media_capability_unavailable`. Collector tạo binding cho `L` trong một chu kỳ quét. Binding Live Facebook (bước 3) vẫn tạo trước `/start`. Khi avatar `active`, ai-connector tự gắn kịch bản đã duyệt ở bước 2a (không cần bấm bind) rồi stream-service xác minh READY; chưa duyệt đủ thì stream ở lại `preparing` và owner gọi `POST …/merchant-preparation/bind` sau khi duyệt. Giá/claim/danh sách sản phẩm đổi sau khi soạn thì bind bị `409 MERCHANT_FACTS_CHANGED` |
| 5 | Operator lấy key của `L` qua công cụ Meta, chạy OBS, chờ ingest ổn định. `POST /platforms/facebook/sessions/{s}/live/binding/publish` | `200`, binding `published`, provider `LIVE`/`LIVE_NOW` |
| 6 | Người xem bên ngoài thấy Live và gửi bình luận marker | Có bản ghi màn hình phía người xem và giờ đồng hồ thực |
| 7 | Để collector chạy thêm ít nhất 3 lần poll. Tùy chọn restart `platform-connector-service` một lần rồi poll tiếp | Inbox vẫn đúng 1 dòng cho comment đó |
| 8 | Không gọi `go-live` để phát. Nếu muốn chứng minh C2 thì gọi một lần không body (`409 MEDIA_CAPABILITY_REQUIRED`) và một lần với `external_session_id` giả (`403`). Sau đó `external_session_id` vẫn là `L` | Live ID không đổi |
| 9 | Dọn dẹp: `POST /streams/{s}/cancel` hoặc `/stop` rồi `/complete`; `POST …/live/binding/end` (cần `VOD`, nếu không thì ghi trung thực `reconciliation_required`); tắt OBS; xóa allowlist và thu hồi connection thử nghiệm; xuất bằng chứng rồi hủy môi trường | Xem E5 |

## Bằng chứng E2–E5

SQL dưới đây chỉ đọc, chạy với vai trò read-only và đặt `app.current_tenant`.

```sql
-- E2: lịch sử trạng thái session và binding
SELECT from_status, to_status, reason, actor_id, occurred_at
FROM stream_session_status_events
WHERE tenant_id = $1 AND session_id = $2 ORDER BY occurred_at;

SELECT state, provider_status, external_session_id, page_id, platform_connection_id, updated_at
FROM facebook_live_bindings WHERE tenant_id = $1 AND session_id = $2;

SELECT external_live_id, external_account_id, platform_connection_id, state, enabled,
       bound_at, page_cursor, last_success_at, last_error_code, ended_at
FROM platform_live_comment_bindings WHERE tenant_id = $1 AND session_id = $2;

-- E4: đúng một canonical event, không quarantine
SELECT id, session_id, platform, external_account_id, platform_connection_id,
       external_message_id, idempotency_key, occurred_at,
       metadata->>'facebook_live_video_id' AS live_id,
       metadata->>'facebook_created_time' AS provider_created_time
FROM platform_comment_inbox
WHERE tenant_id = $1 AND platform = 'facebook' AND external_message_id = $3;

SELECT count(*) FROM facebook_comment_quarantine
WHERE tenant_id = $1 AND source_comment_id = $3;
```

- **E2 — đường hỗ trợ:**
  - status HTTP của các bước 2–5;
  - chuỗi status event `draft/scheduled → preparing`;
  - lịch sử `facebook_live_bindings`;
  - dòng `platform_live_comment_bindings` với `external_live_id = L`, `bound_at` và tiến triển cursor.
- **E3 — chứng cứ bên ngoài:** bản ghi màn hình phía người xem cho thấy Live và bình luận marker của tài khoản không phải operator.
- **E4 — canonical intake:**
  - đúng 1 dòng inbox cho comment `C`, giữ nguyên qua nhiều lần poll và qua lần restart tùy chọn; 0 dòng quarantine;
  - `tenant_id`, `session_id`, `platform='facebook'` và `external_account_id` (Page) khớp session/connection;
  - `platform_connection_id` khớp, metadata `facebook_live_video_id = L`, `idempotency_key = facebook:L:C`;
  - `occurred_at` bằng Graph `created_time`; `metadata.facebook_created_time` trùng từng byte với một lần `GET /{C}?fields=created_time,message` độc lập sau buổi chạy, và khớp đồng hồ người xem.
- **E5 — dọn dẹp:**
  - status cuối của session;
  - binding `ended`/`VOD`, hoặc `reconciliation_required` ghi trung thực;
  - collector binding không còn active;
  - connection đã thu hồi;
  - nhật ký hủy môi trường.
- **Riêng tư:** ID và tên tài khoản người xem là dữ liệu cá nhân. Che chúng trong mọi bằng chứng commit. Không lưu token, App Secret, số điện thoại, mã SMS hay email.

## Dữ kiện cần Meta xác minh trước buổi chạy

Đã đối chiếu tài liệu chính thức ngày 2026-10-01
(`developers.facebook.com/documentation/live-video-api`, bản cập nhật 2026-07-02;
các trang getting-started, guides/streaming, overview và features-reference).
Đây là dữ kiện từ tài liệu, chưa phải quan sát trên Page thử nghiệm:

- Ví dụ Graph hiện hành dùng `v26.0`.
- Live trên Page cần Page token của người có quyền admin Page, với
  `pages_read_engagement` và `pages_manage_posts`. `publish_video` dành cho Live
  trên User, không cần cho Path A.
- Feature "Live Video API" cần App Review và business verification khi dùng dữ
  liệu thật. Ở Development mode chỉ người có app role dùng được (xem mục 7).
- **Điều kiện go-live của Meta:** tài khoản Facebook phải ≥ 60 ngày tuổi, và Page
  phải có ≥ 100 người theo dõi. Nếu không đạt, Meta trả lỗi `200` với subcode
  `1363120` hoặc `1363144`. Page thử nghiệm mới tạo thường không đạt, nên phải
  kiểm tra trước khi đặt lịch buổi chạy.
- `secure_stream_url` phải được dùng trong 24 giờ kể từ khi tạo Live. Mỗi lần phát
  dài tối đa 8 giờ. Bắt buộc RTMPS. Live Video Composer có thể hiển thị stream URL
  cho encoder thủ công (liên quan mục 4).

Còn phải quan sát trên Page thử nghiệm:

1. Thời hạn hỗ trợ của `v26.0`.
2. Giá trị status khi đọc LiveVideo so với mapping của 009 (`UNPUBLISHED`, `SCHEDULED`, `LIVE`, `LIVE_NOW`, `VOD`):
   - có trả `SCHEDULED_UNPUBLISHED`, `LIVE_STOPPED` hay `PROCESSING` không;
   - chuỗi status từ `end_live_video=true` đến `VOD`.
3. `GET /{live-id}` có trả `secure_stream_url` cho Live tạo qua API ở `UNPUBLISHED` và `LIVE` không. 009 coi thiếu là `DESTINATION_MISSING`.
4. Live tạo qua API có hiện trong Live Producer và có lộ key ở đó không.
5. `/{page}/live_videos` (100 dòng đầu, không phân trang) có liệt kê Live unpublished vừa tạo không.
6. Bộ quyền và tên quyền hiện hành, và cổng truy cập "Live Video API" ở Development mode.
7. Người xem không có app role có thấy và bình luận được trên Live của Page ở Development mode không. `/{live}/comments` có trả bình luận đó và có `from` không.
8. Ngữ nghĩa `/{live}/comments`: `order=chronological`, độ ổn định cursor `after` khi đang live, định dạng `created_time` (`+0000`).
9. Cách lấy Page token, `token_expires_at`, và rate limit ở chu kỳ quét 3 giây.
10. Hành vi `POST /{live} status=LIVE_NOW` khi ingest chưa ổn định.

## Thứ tự merge và phụ thuộc

- Migration:
  - `000042` (011) → `000043` (012) → `000044` (013) → `000045` (016) → `000046` (010).
  - 012 giữ nguyên `000043` và không thêm migration ở Phase C.
- Chu trình merge: bằng chứng 011 cần mã C1+C2 của 012 đang chạy, nhưng `000043` không thể lên main trước `000042`. Vì vậy cần môi trường dev cô lập dựng từ SHA ứng viên. Sau đó merge 011 trước, đối chiếu lại 012 trên main mới, rồi mới merge 012.
- P0-FB-010 phải rebase lên cổng `go-live` của 012 và thay `ErrMediaCapabilityRequired` bằng bằng chứng media thật. 012 không đụng LiveKit egress hay vault.
- Rủi ro còn lại (P0-FB-009, đã CLOSED): `/binding/publish` không bị chặn theo trạng thái stream, nên Live Facebook có thể `LIVE_NOW` khi session Livento chưa READY. Ghi nhận và hoãn, hoặc cần phê duyệt sửa 009.
