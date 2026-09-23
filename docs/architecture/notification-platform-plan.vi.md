# Kế hoạch Notification Platform cho Livento

Ngày kiểm tra: **21/09/2026**. Trạng thái: **thiết kế đề xuất và backlog, chưa triển khai platform hoặc chứng minh tải**. Phạm vi hiện tại là thông báo vận hành Livento/Facebook; push, SMS và campaign là các giai đoạn sau. Kết nối [kế hoạch Facebook](facebook-platform-integration-plan.vi.md), [hợp đồng AI](ai-runtime-integration.md) và [kế hoạch Web](../../../Livento-Web/docs/features/notification-platform.md).

## Mục tiêu và hiện trạng

Người bán cần biết Page mất quyền, phiên livestream lỗi, ngân sách AI bị khóa, lời mời workspace và trạng thái xử lý công việc. Mỗi sự kiện phải có một nguồn sự thật, đúng tenant/người nhận, có thể truy vết và không biến retry thành spam. Facebook vẫn là kênh tích hợp ưu tiên; thông báo trong Livento không tự tạo quyền gửi Messenger/SMS cho khách mua hàng.

| Thành phần hiện có | Bằng chứng trong mã | Khoảng trống |
|---|---|---|
| Lời mời workspace | `cmd/tenant-service/internal/usecase/tenant.go`, `internal/notification/email.go` | Ghi lời mời rồi gọi mailer đồng bộ; lỗi gửi dẫn tới revoke. Timeout sau khi SMTP đã nhận có thể khiến người nhận có link bị revoke. Cần migration hành vi và test rõ ràng |
| Inquiry khách hàng | `cmd/customer-service/internal/usecase/customer.go`, `internal/notification/email.go` | Bỏ qua lỗi `Notify`; mailer chưa cấu hình trả nil. Chưa có delivery ledger để phân biệt không gửi và đã gửi |
| SMTP dùng chung | `pkg/mailer/mailer.go` | `DialAndSend`; chưa có durable intent, provider receipt hay idempotency xuyên retry; không suy ra delivered từ nil error |
| Event bus | `pkg/eventbus/producer.go`, `consumer.go` | Kafka, RequireAll, retry/DLQ đã có; key hiện tại là **tenant_id**, chưa phải tenant+recipient. Không đổi toàn bộ key của event cũ để phục vụ notification |
| Realtime | `cmd/realtime-gateway` | SSE và replay buffer đã có; buffer không thay inbox bền vững, phải kiểm tra cơ chế fan-out theo instance trước scale |
| Frontend | `Livento-Web/apps/studio`, `packages/contracts` | Cần inbox/preference/receipt DTO riêng; toast hiện hữu không phải bằng chứng có platform notification |

Không có claim hệ thống hiện tại hỗ trợ 50 triệu người hay 500.000 thông báo/phút. Không tạo microservice rỗng để đánh dấu hoàn thành. Nếu tách `cmd/notification-service`, phải cùng lúc bổ sung service catalog, go.work, OpenAPI, migration, gateway route, CI, observability và cấu hình môi trường theo quy ước dự án.

## Thuật ngữ và ranh giới

- **Intent**: yêu cầu thông báo nghiệp vụ có business key; một intent có thể được phép chọn nhiều kênh nhưng không mặc định nhân bản tất cả.
- **Delivery**: một người nhận, một kênh, một phiên bản template đã đóng băng. **Attempt**: một lần thử giao cho provider.
- **Accepted**: Livento đã ghi bền vững; **provider_accepted**: provider đã nhận; **delivered**: có bằng chứng đúng nghĩa của kênh; **read**: hành động đọc được xác nhận. Các trạng thái không hoán đổi.
- **Recipient**: người dùng/thành viên được phép nhận trong tenant; không lấy danh sách người xem Facebook làm danh sách marketing tự động.
- **Simulation**: dữ liệu thử tải hoặc MiroFish có nhãn và namespace riêng, tuyệt đối không cộng vào analytics khách hàng.

## Luồng xuyên Backend – Database – AI – Frontend

```mermaid
flowchart TD
    P[Facebook connector / tenant / customer / AI adapter] --> T[Transaction nghiệp vụ + outbox]
    T --> R[Relay có lease và retry]
    R --> I[Notification intake: schema, tenant, dedupe]
    I --> D[(PostgreSQL: intent, template snapshot, delivery, outbox)]
    D --> Q[Kafka: kênh + mức ưu tiên]
    Q --> W[Worker: consent, quiet hours, TTL, cap, quota]
    W --> A[Adapter email / push / SMS]
    W --> F[(Inbox bền vững)]
    A --> C[Receipt đã xác thực và khử trùng]
    C --> D
    F --> S[Realtime gateway: tín hiệu cập nhật]
    S --> U[Studio tải inbox theo cursor]
    W --> L[Retry có lịch / DLQ / outcome_unknown]
    D --> O[Metrics và audit đã giảm dữ liệu]
```

Producer ghi thay đổi nghiệp vụ và outbox trong **cùng transaction** của chính service đó. Relay đánh dấu publish sau ACK; nếu crash trước đánh dấu, consumer nhận lặp và phải khử trùng. Consumer ghi inbox/delivery và receipt/outbox tiếp theo trước commit Kafka offset. Không dùng distributed transaction giữa database, Kafka và provider. [AWS transactional outbox](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/transactional-outbox.html).

Intake xác thực service identity, scope loại sự kiện, tenant từ nguồn tin cậy, recipient membership, schema/version, kích thước, TTL và idempotency key. Không chấp nhận browser tùy ý truyền địa chỉ email/điện thoại, nội dung HTML hoặc `priority=critical`. Rate limit trước xử lý tốn tài nguyên. Chỉ trả 202 sau durable commit, kèm intent ID và trạng thái `accepted`; DB lỗi trả lỗi, không báo đã gửi.

Policy ban đầu chọn kênh và freeze nội dung đã render cùng locale/template version, policy version, payload hash. Worker kiểm tra **lại** consent, membership, TTL, quiet hours và caps ngay trước mỗi dispatch; nội dung freeze không làm consent cũ tiếp tục có hiệu lực. Với fan-out lớn, snapshot phiên bản template/dữ liệu chiến dịch trước; render từng người nhận khi chunk được tiếp nhận, rồi giữ nguyên qua retry. Không render hàng triệu nội dung ngay trong request mở campaign.

## Chống gửi trùng và trạng thái không chắc chắn

Redis `GET` rồi `SET` có race. `SETNX` trước gửi có thể mất delivery khi worker chết; đánh dấu sau gửi vẫn có cửa sổ gửi trùng. Redis chỉ hỗ trợ cache/cap, không là delivery ledger duy nhất.

Đề xuất unique persistent key `(tenant_id, producer, event_id, recipient_id, notification_type)` cho intent và `(tenant_id, intent_id, recipient_id, channel, semantic_slot)` cho delivery. Cùng key nhưng payload hash khác trả conflict, không thay nội dung đã nhận. TTL của dedupe phải dài hơn toàn bộ retry/replay/redrive window, không mặc định 24 giờ. Re-send chủ động cần business key mới, reason, actor và audit.

Worker claim bằng lease có fencing/version và optimistic update. Attempt phải được ghi trước network side effect. Dùng stable provider idempotency key nếu provider hỗ trợ; không tự cho rằng Message-ID SMTP có guarantee này. Timeout/crash sau gửi dẫn đến `outcome_unknown`; reconcile receipt/provider lookup nếu có. Nếu provider không hỗ trợ tra cứu hoặc idempotency, cần policy giới hạn resend theo loại, ghi rủi ro duplicate, không đánh dấu thất bại chắc chắn rồi retry vô hạn.

`accepted → queued/deferred → dispatching → provider_accepted → delivered` là luồng thường; nhánh kết thúc gồm `suppressed`, `expired`, `failed_permanent`, `cancelled`, `dead_letter`; `outcome_unknown` cần reconciliation. `read_at` là thuộc tính riêng của inbox, không ghi đè trạng thái vận chuyển. Receipt trễ/lặp/đảo thứ tự phải đối chiếu attempt, provider event ID và transition hợp lệ; không để `queued` ghi đè `delivered`.

Kafka ordering chỉ trong một partition của một topic. Notification topic mới dùng key tenant+recipient để giảm hot tenant; không hứa ordering toàn cục qua nhiều kênh, retry topics hay repartition. Exactly-once trong Kafka không tự mở rộng sang SMTP/APNs/FCM. [Kafka delivery semantics](https://kafka.apache.org/41/design/design/).

## Preference, fairness và điều phối

| Chính sách | Quy tắc đề xuất |
|---|---|
| Security/transactional/marketing | Server allowlist từng type và priority; pool/quota dành riêng security, transactional; marketing không mượn capacity khiến OTP trễ |
| Consent | Scope theo tenant/người nhận/type/channel/purpose, version và thời điểm; marketing default off khi thiếu bằng chứng. Tắt kênh có hiệu lực với cả message đang đợi |
| Quiet hours | IANA timezone, hỗ trợ qua nửa đêm/DST; thiếu timezone dùng chính sách workspace đã công bố. Defer tới thời điểm hợp lệ nếu còn TTL; không đánh thức worker bằng sleep dài |
| Frequency cap | Atomic reservation theo user/channel/type và cross-channel business key; giới hạn tenant và quota provider. Hoàn trả reservation chỉ theo transition đã định nghĩa; outcome_unknown không tự hoàn lại |
| Priority override | OTP/fraud có policy riêng đã định nghĩa, tối thiểu dữ liệu và audit; frontend không thể tự vượt opt-out/quota |
| Fallback | Chỉ type và nguyên nhân được allowlist; lease riêng cho fallback chain. Không coi “chưa đọc” là provider failure để gửi SMS marketing |
| Bulk | Cursor/keyset theo recipient ID; chunk ID bền vững, checkpoint, pause/cancel, fair scheduling giữa tenant, chống một campaign độc chiếm queue |

Retry dùng exponential backoff+jitter, max attempts, max elapsed time, TTL và Retry-After; 429 không gây retry storm. Delay lưu `next_attempt_at` hoặc scheduled queue; không chặn partition bằng sleep. Circuit breaker theo provider/region/account, recovery có gradual ramp, quota vẫn kiểm tra khi half-open. Queue backlog không được autoscale vượt quota provider hoặc ngân sách đã cấp.

## Database, dữ liệu nhạy cảm và AI

Schema đề xuất (chưa migration): `notification_intents`, `notification_deliveries`, `notification_attempts`, `notification_deduplication_keys`, `notification_preferences`, `notification_endpoints`, `notification_inbox`, `notification_outbox`, `notification_provider_receipts`, `notification_redrive_audit`. Các quan hệ business dùng composite FK có tenant; workspace membership được kiểm tra khi nhận và gửi. Row level security cần test bằng role runtime, không chỉ database owner.

Partition attempt/receipt theo thời gian, index nhỏ cho `(status, next_attempt_at)` và inbox `(tenant_id, recipient_id, created_at, id)`. **Unique gồm partition date không bảo đảm dedupe xuyên ngày**; giữ bảng key không partition theo ngày hoặc thiết kế registry có uniqueness đúng phạm vi. Shard/partition theo đo đạc, không chèn thêm database vì mục tiêu tải chưa đo. ClickHouse phù hợp aggregate delivery metrics; PostgreSQL vẫn là nguồn quyết định dispatch/dedupe. Redis hỏng không được bỏ qua consent hoặc gửi vô hạn.

Mã hóa endpoint và rendered payload nhạy cảm, key rotation có version/AAD tenant, log allowlist metadata. Kafka/DLQ mang ID hoặc payload tối thiểu có bảo vệ; không ghi OTP, invitation token, Page token hay stream URL vào logs/traces. OTP dùng challenge ID, TTL ngắn và payload hạn chế; không giữ OTP trong audit 90 ngày. Policy retention theo loại dữ liệu: 90 ngày chỉ là **giả định sizing**, chưa là chính sách giữ toàn bộ nội dung. Xóa phải phủ DB/cache/archive/vector/analytics; backup có hạn giữ và quy trình tái áp dụng deletion sau restore. Không lưu lại dữ liệu bị xóa bằng redrive cũ.

Endpoint push gắn user/device/session đã xác thực; logout/thu hồi membership vô hiệu hóa binding tương ứng. Link trong nội dung chỉ là route được allowlist, xác thực quyền lại khi mở; không dùng URL tùy ý từ comment Facebook. Escape biến template; preview và nội dung AI không được render HTML thô.

AI chỉ được đề xuất bản nháp nội dung phù hợp trước approval/version freeze. OTP, routing, quyền, consent, giá hàng, tồn kho và ngân sách phải do code/catalog quyết định. RAG giữ tenant/source/version/expiry và không đưa PII vào model mới. Runtime AI chỉ phát event hợp đồng qua adapter hiện hữu; không sửa hai repository bị cấm. MiroFish và load fixture có `data_origin=simulation`, không đi provider thật, không vào KPI khách hàng.

## Hợp đồng kênh chính chủ đã kiểm tra

| Nguồn, kiểm tra 21/09/2026 | Hệ quả cho thiết kế |
|---|---|
| [FCM scale](https://firebase.google.com/docs/cloud-messaging/scale-fcm) | 429 tôn trọng Retry-After; khi thiếu header tài liệu nêu 60 giây; 500 backoff+jitter, dừng retry khi hết TTL. Ví dụ bucket 600K/phút không phải quota đã cấp cho Livento |
| [FCM registration management](https://firebase.google.com/docs/cloud-messaging/manage-tokens) | Tài liệu hiện nêu FID và API đăng ký mới, phân biệt legacy tokens. Cần chốt SDK/platform/version trước DTO endpoint; không đổi token thành FID bằng suy đoán. UNREGISTERED là vĩnh viễn; INVALID_ARGUMENT chỉ chứng minh registration sai khi payload đã hợp lệ |
| [SES event payloads](https://docs.aws.amazon.com/ses/latest/dg/event-publishing-retrieving-sns-contents.html) | Send, Delivery, Bounce, Complaint là sự kiện khác nhau. Delivery tới mail server không chứng minh người nhận đọc; hard bounce/complaint phải ngừng gửi theo policy |
| [APNs errors](https://developer.apple.com/documentation/usernotifications/handling-error-responses-from-apns) | Trang JS chưa trích được nội dung đầy đủ trong lần này; chưa chốt bảng error/TTL APNs. Native push chưa thuộc lát cắt đầu |

Chưa chọn SMS provider, chưa xác minh sender registration/region/quota/cost; kênh này `not_configured`, không gửi fallback thật. Các nguồn trên chỉ là hợp đồng tham chiếu, không tạo tài khoản hay gọi API gửi tin. Tích hợp Meta tiếp tục theo [hồ sơ Facebook](source-review-2026-09-21.vi.md).

## Capacity: giả định, không phải benchmark

Đơn vị đầu vào là **delivery sau fan-out theo người nhận/kênh**, không phải một event campaign. Nếu 200 triệu là intent, phải nhân số delivery trung bình/intent trước khi sizing. Dùng KB/GB/TB thập phân; chưa gồm index, WAL, metadata Kafka, backup, egress hoặc bản sao receipt/attempt.

| Đại lượng | Công thức | Kết quả giả định |
|---|---|---|
| Trung bình | 200.000.000 / 86.400 | 2.314,81 delivery/s |
| Peak | 500.000 / 60 | 8.333,33 delivery/s |
| Capacity dự trù | peak × 1,05 attempt/delivery ÷ 0,70 utilization | 12.500 attempt/s |
| Payload/day | 200 triệu × 2.000 byte | 400 GB/ngày |
| 90 ngày | 400 GB × 90 | 36 TB raw; 108 TB nếu 3 bản sao, chưa overhead |
| Burst 10 triệu | 10 triệu / 8.333,33 | Tối thiểu 20 phút khi không có traffic khác/quota bottleneck |
| Outage 10 phút tại peak | 8.333,33 × 600 | 5 triệu delivery backlog |
| Drain sau outage | backlog / (12.500 / 1,05 − 8.333,33) | Khoảng **23,33 phút**, nếu provider cấp đủ capacity và traffic giữ peak |
| Concurrency tại mean latency 250 ms | 12.500 attempt/s × 0,25 s | 3.125 request in-flight; cần đo phân phối latency, không chỉ mean |

8.500/s chỉ hơn peak khoảng 2%, chưa đủ chứng minh headroom. Worker/partition count phải từ benchmark throughput thực của handler, network, DB và provider. Ví dụ worker concurrency 64 ở 250 ms có trần lý tưởng 256 attempt/s; đây không phải chứng minh có thể triển khai 49 worker và đạt SLO. Không cộng thêm headroom/retry nhiều lần vào cùng công thức.

Estimator offline và snapshot giả định: [script](../../scripts/estimate-notification-capacity.py), [JSON](source-reviews/2026-09-21/notification-capacity.json). Script không kết nối DB/provider, không tạo traffic, không khẳng định chi phí hoặc công suất đã mua.

## Backlog liên kết và tiêu chí hoàn tất

Mọi mục bên dưới đang **open**; owner là vai trò đề xuất, chưa gán nhân sự hoặc cam kết ngày giao. FB-00 có deadline riêng; thứ tự notification không được làm trễ migration Facebook.

| ID | Ưu tiên / owner / phụ thuộc | Tiêu chí hoàn tất xuyên API, Web, DB, AI |
|---|---|---|
| NT-00 | P0 / Backend + Product | Chốt type/purpose/priority/recipient/retention, phân biệt user với khách mua; chuẩn hóa DTO và error/status trước code, freeze semantic definitions |
| NT-01 | P0 / Backend + Data / NT-00 | Outbox atomic tại tenant/customer producer, persistent dedupe, tenant FK/RLS, encrypted payload; test crash trước/sau commit, duplicate và key conflict. Invitation không revoke chỉ vì timeout ambiguous |
| NT-02 | P1 / Backend + Web / NT-01 | Inbox bền vững, cursor stable, unread/read idempotent, SSE hint+refetch; user khác/tenant khác bị từ chối; reload/offline/reconnect không mất hoặc nhân bản item |
| NT-03 | P0 / Backend + Web / NT-00 | Preference versioned, opt-out áp dụng queued work, IANA quiet hours/DST, caps atomic, conflict khi hai tab sửa; UI rõ “Đã lưu”, phân biệt kênh chưa cấu hình |
| NT-04 | P1 / Backend / NT-01/03 | Email worker thay SMTP đồng bộ từng producer sau feature gate; immutable template, attempt ledger, permanent/transient/unknown, receipt auth và suppression. Không gửi song song cả đường cũ và mới |
| NT-05 | P1 / Backend + DevOps / NT-01 | Queue/pool/quota theo priority+channel, fair tenant, bounded retry, circuit breaker, DLQ/redrive có RBAC/audit/TTL/consent check; dùng key mới riêng notification |
| NT-06 | P1 / Backend + AI + Web / NT-02/03 | Event Facebook revoke/live failure/quota và AI budget/session failure theo contract; gom cảnh báo có business key, không lộ provider credentials; link tới đúng workspace/session |
| NT-07 | P2 / Backend + Web / NT-03/05 | Web push user gesture, đăng ký/refresh/revoke endpoint theo SDK đã chọn; test denied permission, shared device/logout; APNs native tách riêng nếu có app native |
| NT-08 | P2 / Backend + Product / NT-05 | SMS/campaign chỉ sau khi có provider/region/quota/chi phí và consent thực; chunk/resume/cancel, fallback policy, không xuất PII ra dịch vụ mới khi chưa có phạm vi cho phép |
| NT-09 | P0 / QA + Security / xuyên suốt | IDOR/RLS, template injection/deeplink SSRF, token/PII redaction, restore/deletion và replay qua ngày. Tenant isolation cả cache, DLQ, analytics và RAG |
| NT-10 | P1 / QA + DevOps / NT-02–06 | Benchmark bằng fake provider: peak/spike/outage/retry storm/kill worker/DB restart/rebalance/receipt reorder. Report cấu hình máy, seed, phân phối kênh, latency p95/p99, throughput, queue age, duplicates, drops, resources |
| NT-11 | P1 / QA + Product / NT-09/10 | Canary được phép trên môi trường thật sau khi gates đạt; rollback tắt producer mới/pause worker, giữ outbox/delivery để reconcile. Không migration down phá ledger hoặc redrive hàng loạt chưa xem trước |

SLO ứng viên cần phê duyệt theo số đo: durable acceptance p95 <200 ms; security queue age p95 <2 s; in-app visible p95 <5 s ở tải đã công bố. Đây là mục tiêu thiết kế, không SLA hiện hành. Dashboard phân biệt accepted/provider_accepted/delivered/read, queue oldest age/lag, retry amplification, DLQ, outcome_unknown, quota và latency từng provider/priority. Label metric có cardinality hữu hạn; không user/email/tenant ID/raw URL. Error budget và runbook quyết định alert; không gửi thông báo mỗi lần poll khỏe mạnh.

## Kiểm chứng và cách tiếp tục

Lần này chỉ đọc source, lập kế hoạch và kiểm tra công thức offline. Chưa load test, migration hoặc kết nối provider notification. Gate tiếp theo là NT-00/01/02/03 cho inbox và email transactional, chạy cùng lát cắt Facebook FB-01/02/05/06. Test integration DB/Kafka/restore và browser vẫn phải có bằng chứng riêng; unit test hiện hữu không thay thế.
