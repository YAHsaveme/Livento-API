# Kế hoạch tích hợp Facebook cho Livento

Ngày cập nhật implementation: **22/09/2026**; hồ sơ nguồn nền tảng: 21–22/09. Trạng thái: **đã triển khai một phần OAuth/Web/receipt; chưa nghiệm thu Facebook production**. Tiến độ và bằng chứng: [lộ trình thực thi](facebook-delivery-roadmap.vi.md).

Theo yêu cầu hiện tại, Facebook thay thế thứ tự ưu tiên đa nền tảng trong kế hoạch TikTok cũ. Chỉ triển khai trong Livento-API và Livento-Web; AI runtime và product-spec chỉ được đọc. Hồ sơ nguồn, deadline và upstream nằm trong [rà soát 21/09](source-review-2026-09-21.vi.md). Backlog UI đối ứng: `Livento-Web/docs/features/facebook-integration.md`.

## Mục tiêu và phạm vi

Doanh nghiệp đăng nhập Facebook, chọn đúng Page được ủy quyền, chuẩn bị KOL AI và catalog đã duyệt, kiểm tra đích phát/bình luận rồi chủ động phát RTMPS. Livento phải kiểm chứng riêng quyền tài khoản, quyền ứng dụng, nội dung, media, thu bình luận và phản hồi AI. OAuth thành công không có nghĩa mọi công cụ Facebook đã sẵn sàng.

Page là lát cắt đầu tiên vì adapter hiện có lưu `account_type=facebook_page`. Tài liệu Live vẫn mô tả User/profile với `publish_video`; đây là phạm vi cần xác minh và adapter riêng, không được suy ra từ Page OAuth. Groups API đã ngừng; không xây chức năng dựa trên `publish_to_groups`. Messenger, Page content/insights, catalog, quảng cáo và Conversions API là các family có permission, quota, chính sách và nghiệm thu riêng. Instagram/WhatsApp không thuộc lượt triển khai này.

## Hiện trạng được xác minh trong source

| Thành phần | Đã có | Khoảng trống phải đóng |
|---|---|---|
| OAuth | Code exchange, long-lived User token; `/me/permissions` và `/me/accounts` phân trang có giới hạn/cursor kiểm tra; state một lần, Page token riêng | Còn granular Page grants, data access expiry và Login for Business theo App thực; chưa canary provider |
| Quyền | Đọc granted/declined/expired thực, bỏ requested-scope fallback cho Facebook; giữ Page tasks/timestamp/source; thêm `pages_read_user_content` và `auth_type=rerequest` | Snapshot user grants không chứng minh quyền từng asset, App Review hoặc eligibility Live; còn lifecycle revoke/inactivity |
| LIVE | Vault mã hóa đích phát, stream service/LiveKit egress | `liveControlAdapterAvailable` chỉ trả true cho TikTok; chưa có Facebook create/end LiveVideo adapter |
| Comments | `internal/facebookapi/client.go`: `GET /{liveVideoID}/comments`, cursor, token trong header; collector có lease/backoff | Chưa có canary Page thật; chưa đọc quota usage headers; SSE chưa triển khai |
| Webhook | Challenge/HMAC SHA-256; từng entry/change/messaging/standby có receipt và ownership riêng; bounded batch, giữ numeric ID lớn, retry/rebatch dedupe | Chưa subscription reconciliation, exact post/LiveVideo projection, edit/delete hoặc replay receipt cũ; `processed` chưa có nghĩa AI đã nhận |
| Database | Migration 000021 token encryption; 000028 inbox với unique/tenant FK/RLS; 000029 binding; 000033 durable webhook; 000035 OAuth state | Chưa chứng minh role DB thực tế thực thi RLS, retention/xóa xuyên pipeline, restore hoặc tải lớn |
| Web | Client/callback, Page ID, trạng thái thiếu quyền/chưa xác minh/đã ngắt và nút reconnect; shared contract/OpenAPI đồng bộ | Subscription health, granular capability và live-control UI còn cần hợp đồng; không thêm nút gọi route chưa có |
| AI | Bốn snapshot/60 operations khớp checkout AI `eead8f2e211b77c4c40e925c7c8e6d7284634684` | Hợp đồng khớp không chứng minh GPU/provider/LiveKit/Facebook hoạt động end-to-end |

Các đường `internal/...` ở bảng thuộc `cmd/platform-connector-service`. Kiểm tra cấu hình chỉ đọc `.env.example` và source, không đọc secret hay suy đoán version đang chạy.

## Hợp đồng Facebook cần triển khai

Tất cả Graph calls phải pin version đã kiểm chứng, dùng HTTPS và credential phía server. Hướng nghiên cứu mới là v26.0; chưa tự đổi cấu hình triển khai. Nguồn [Live](https://developers.facebook.com/docs/live-video-api/), [broadcast](https://developers.facebook.com/documentation/live-video-api/guides/streaming), [Pages](https://developers.facebook.com/docs/pages-api/getting-started/), [Page webhook](https://developers.facebook.com/docs/graph-api/webhooks/getting-started/webhooks-for-pages), kiểm tra 21/09/2026.

| Nghiệp vụ | Endpoint upstream | Quyền/token và điều kiện | Kết quả an toàn cho Web |
|---|---|---|---|
| Chọn Page | `GET /me/accounts` hoặc `/{user-id}/accounts`, phân trang | User token; Page tasks và grants thực nhận | ID/name/avatar/tasks đã lọc, không trả Page token |
| Tạo phát Page | `POST /{page-id}/live_videos` | Page token; `pages_manage_posts`, `pages_read_engagement`; App Review và điều kiện Live | Mapping LiveVideo nội bộ; stream secret lưu Vault |
| Xem trạng thái/dừng | `GET /{live-video-id}?fields=...`; `POST /{live-video-id}?end_live_video=true` | Page sở hữu đúng LiveVideo; xác minh permission theo endpoint/version | State hữu hạn, lỗi có mã; tách “đã tạo” với “đang phát” |
| Thu bình luận/reactions | `GET /{live-video-id}/comments`, `/reactions` | Quyền endpoint và Page token đã kiểm chứng, exact session mapping | Event chuẩn hóa qua moderation; không nhận tenant từ payload Facebook |
| SSE tùy chọn | `GET /{live-video-id}/live_comments`, `/live_reactions` trên `streaming-graph.facebook.com` | Phải kiểm chứng token transport, reconnect và version riêng | Connector server nhận SSE rồi dùng realtime Livento; không đưa token Meta vào browser |
| Page subscriptions | `POST /{page-id}/subscribed_apps`, `GET /{page-id}/subscribed_apps` | `pages_manage_metadata`, `pages_show_list`; Page token và task phù hợp | Trạng thái subscription đã đối soát; `feed` khác `messages` |
| Messenger tương lai | `messages` webhook và Send API theo hợp đồng riêng | `pages_messaging`, MESSAGING task, messaging policy/window cần nghiên cứu tiếp | Không tự nhắn người xem chỉ vì họ bình luận |
| Page content/insights tương lai | Feed/posts/media/insights theo endpoint cụ thể | Minimal grants và App Review; không dùng danh sách scope chung để mở tất cả | Chỉ hiện capability đã được backend xác minh |

Tài liệu Pages Getting Started hiện viết `pages_manage_read_engagement`. [Permissions Reference](https://developers.facebook.com/documentation/development/permissions), cập nhật 14/09 và đọc 21/09, xác nhận tên `pages_read_engagement`; không thấy `pages_manage_read_engagement` trong bảng quyền. Dùng tên canonical, không sao chép scope bất nhất. Reference cũng tách **`pages_read_user_content` cho nội dung do người dùng/Pages khác đăng, gồm comments**, khác `pages_read_engagement` cho nội dung của Page. Scope UGC chưa có trong danh sách OAuth local; FB-01/02 phải đối chiếu endpoint cụ thể, App Review và grants để không suy ra đọc được mọi comment chỉ từ scope hiện tại. Không tự mở quyền trong lần rà soát.

Reference nêu dependencies: `pages_manage_metadata` và `pages_read_engagement` cần `pages_show_list`; `pages_manage_posts` cần cả `pages_read_engagement` và `pages_show_list`. Advanced Access yêu cầu Business Verification; data-handling questions và Data Use Checkup có thể áp dụng. Permission không dùng 90 ngày cần người dùng cấp lại theo tài liệu; không đồng nhất điều này với thời hạn access token. Livento phải kiểm tra dashboard/grant thật trước public rollout.

Live API yêu cầu tài khoản Facebook ít nhất 60 ngày; Page hoặc professional-mode profile ít nhất 100 followers theo tài liệu đã đọc. Đây không phải toàn bộ điều kiện eligibility. Chưa có bằng chứng mọi tài khoản/thị trường Việt Nam hoặc mọi loại nội dung đều được cấp quyền. Lưu kết quả eligibility theo Page/thị trường/thời điểm; trạng thái chưa biết phải hiện rõ.

Changelog Live yêu cầu RTMPS và ghi scheduling bằng `planned_start_time` đã bị loại từ năm 2021, dù sidebar còn mục Schedule. Không xây scheduling dựa trên navigation hoặc sample cũ. Không dùng `overlay_url` đã loại ở v24+.

## Luồng Backend–Frontend–Database–AI

```mermaid
flowchart LR
  Web[Studio: KOL, Page, sản phẩm] --> Gateway[Livento Gateway và quyền workspace]
  Gateway --> Platform[Platform connector]
  Platform --> Grants[(PostgreSQL: grants, binding, Vault)]
  Platform --> Meta[Facebook Graph và RTMPS]
  Meta --> Receipt[Webhook hoặc collector]
  Receipt --> Inbox[(Durable inbox theo tenant và phiên)]
  Inbox --> Moderation[Moderation, consent, budget]
  Moderation --> Connector[AI connector]
  Connector --> AI[AI runtime hiện có]
  AI --> Media[LiveKit compositor và egress]
  Media --> Meta
  Inbox --> Realtime[Realtime và số liệu quan sát]
  Realtime --> Web
```

Livento giữ toàn bộ token Meta, tenant/actor, Page/LiveVideo ownership và ngân sách. AI chỉ nhận event tối thiểu cùng catalog/claim đã duyệt; không nhận stream key hoặc toàn bộ hồ sơ Facebook. Comments, URL và nội dung RAG là dữ liệu không tin cậy, không phải chỉ thị gọi tool hay thay quyền.

Grant, connection, stream session, LiveVideo và destination phải liên kết có tenant FK. Đối với một Page được gắn nhiều workspace, cần chính sách ownership/grant rõ ràng; không fan-out comment tới tất cả tenant dựa riêng Page ID. Mapping chưa rõ phải cách ly và đối soát. Object ID của Facebook là chuỗi xuyên Go/JSON/TypeScript.

Webhook phải xác minh raw bytes trước parse; challenge token không thay App Secret. Duyệt mọi entry/change, ghi bền rồi ACK, không đợi AI. Tài liệu cho phép batch tới 1.000 update và retry giảm dần trong 36 giờ; đây là cửa sổ delivery của Meta, không phải retention Livento. `entry.time` là thời điểm gửi notification, không mặc nhiên là thời điểm nghiệp vụ. Không áp dụng quy tắc “quá 5 phút là replay” để làm mất retry hợp lệ; dedupe bền theo event/object và reconciliation riêng.

Page-token calls chịu BUC quota; không áp dụng máy móc công thức app `200 × users/giờ`. Theo [Rate Limits](https://developers.facebook.com/docs/graph-api/overview/rate-limiting), Page quota được mô tả theo `4.800 × engaged users/24 giờ`. Đọc `X-App-Usage`, `X-Business-Use-Case-Usage`, mã throttle và `estimated_time_to_regain_access` khi có; điều phối chung theo app/Page để một tenant không làm nghẽn toàn bộ hệ thống. Giới hạn thực còn phụ thuộc endpoint/CPU/time; số này không phải capacity được bảo đảm cho Livento.

## Backlog và tiêu chí nghiệm thu chung

Các ID dưới đây dùng chung trong API và Web. FB-01/02/05 đang **in progress**, đã có các phần implementation nêu trên; các ID khác còn **open**. Không ID nào được đóng chỉ vì test local pass.

| ID | Ưu tiên / phụ thuộc | Công việc và tiêu chí hoàn tất |
|---|---|---|
| FB-00 | P0; trước 24/09/2026 nếu dùng v20 | Chủ môi trường xác nhận version từng Graph client/App subscription mà không chia sẻ secret. Lập migration lên version còn hỗ trợ; contract test, canary và rollback. Không đợi lịch tuần 28/09 để xử lý deadline 24/09 |
| FB-01 | P0; chặn mọi mutation | Granted scopes/tasks thực; bỏ giả định requested=granted; xác minh pages_read_user_content cho UGC theo endpoint và dependencies quyền; phân trang Page an toàn chỉ tới host chính thức; kiểm thử quyền bị từ chối, nhiều Page, revoke/data-access expiry/inactivity, code replay và actor/tenant sai. Reconnect Facebook thay refresh_token giả |
| FB-02 | P0; FB-01 | Subscription reconciliation + project mọi entry/change; dedupe webhook/polling cùng comment; add/edit/remove, out-of-order, nhiều Page/tenant, receipt restart, dead-letter. ACK sau durable commit; disconnect ngừng dispatch |
| FB-03 | P0; FB-01 | Chốt eligibility/review/market; RTMPS-only cho Facebook; Vault giữ secret; định danh exact LiveVideo. Test SSRF/DNS/redirect, sai Page/session, token và stream URL không lọt log/UI/trace |
| FB-04 | P1; FB-01/03 | Adapter create/status/end LiveVideo; ledger idempotency trước side effect, xử lý timeout `outcome_unknown` và reconcile trước retry để tránh tạo live trùng. Stop có bù trừ khi AI/egress lỗi; không bật delete VOD mặc định |
| FB-05 | P1; FB-01–04 | Readiness theo capability; UI “Tài khoản → Page → Phiên → Bình luận → KOL AI”, không dùng `connected` để suy ra đang phát. DTO/OpenAPI/client khớp, loading/empty/permission/error/reconnect đầy đủ |
| FB-06 | P1; FB-02 | Quota shared, bounded exponential backoff+jitter, Retry-After và BUC wait; fair scheduling, circuit breaker, queue age/lag và redrive có kiểm soát. Load test bằng provider fixture, không gây tải Meta |
| FB-07 | P0; xuyên suốt | Retention theo dữ liệu, revoke/deauthorization/deletion contract, kiểm tra RLS bằng role runtime thực, mã hóa/rotation, backup restore và tenant isolation. Xóa/ẩn phải lan tới inbox, analytics, search/vector cache và lịch sử AI có liên quan |
| FB-08 | P0; FB-02/03 | Comment → moderation → catalog/RAG tenant → AI → media → Facebook. Test prompt injection, PII, sản phẩm hết hàng, claim hết hiệu lực, version catalog, duplicate speech, budget lock, kill switch và không lẫn simulation |
| FB-09 | P1; FB-00/01 | Metric registry có source/version/unit/window/fetched_at/status; thay metric Insights đã bỏ bằng metric hiện hành đúng định nghĩa. Missing permission/removed/delayed không biến thành 0; không tính doanh thu từ reaction/view |
| FB-10 | P2; sau Page LIVE | Lập hợp đồng riêng cho Messenger, posts/media, catalog, ads, Conversions API và quyền business assets. Không dùng Commerce Order Management đã sunset; giữ đơn/tồn kho/thanh toán Livento theo nguồn thực |
| FB-11 | P1; trước public rollout | App Review evidence: screencast toàn luồng, tài khoản thử nghiệm được phép, privacy/deletion, business verification nếu áp dụng, scope justification và quyền bên thứ ba. Không submit hoặc đổi quyền trong automation |
| FB-12 | P1; FB-01–11 | Rehearsal được chủ Page cho phép: reconnect, live start/end, comment nhiều tenant, mất mạng, revoke, quota, restart và restore. Đo latency/cost/error/lag; chỉ chốt production khi có bằng chứng thật |

FB-07/08 dùng kiến trúc AI và DB hiện hữu; không thêm vector database hoặc runtime mới chỉ để có RAG. Hợp đồng operator toàn cục của AI không được biến thành endpoint công khai cho owner tenant.

## Tự động hóa và ranh giới vận hành

Heartbeat `c-p-nh-t-t-ch-h-p-livento` chạy thứ Hai 09:00 Asia/Saigon trong task Facebook hiện tại. Đọc hồ sơ trước, kiểm tra changelog/version/endpoint/quyền/quota/review/market/deadline, cập nhật backlog hai repo. Khi không có thay đổi đáng xử lý thì im lặng; chỉ thông báo thay đổi ảnh hưởng Livento, deadline, lỗi, mốc hoàn tất hoặc yêu cầu thao tác.

`scripts/review-skill-sources.py` chỉ đọc metadata công khai qua HTTP/Git và hash manifest, xuất JSON; không cài/chạy skill/runtime. `--local-only` kiểm tra offline; `--prior-review` so với các HEAD đã xác minh của kỳ trước để không báo lặp cùng diff. Source diff không tự chứng minh tương thích; cần đọc thay đổi trước quyết định. `scripts/verify-ai-contracts.py --ai-root ../ai-livestream-commerce-vn` chỉ đọc upstream. Chưa có automation nâng cấp version Meta, xin quyền, deploy hay tạo traffic trả phí.

Trước release, gate phải bao phủ API contract, role/tenant DB, browser PC/tablet/mobile, webhook replay và media canary. Unit test hoặc schema hash không thay các gate này. Rollback ưu tiên tắt capability/worker mới, dừng egress, giữ receipt để reconcile; không tự chạy migration down phá dữ liệu.
