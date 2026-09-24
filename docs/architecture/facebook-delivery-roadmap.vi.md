# Lộ trình thực thi Facebook cho Livento

Ngày lập: **22/09/2026, Asia/Saigon**. Chủ kỹ thuật: nhóm phát triển Livento; chủ quyền truy cập và nghiệm thu Meta: chủ ứng dụng/chủ Page. Tài liệu này chuyển [backlog Facebook](facebook-platform-integration-plan.vi.md) thành các mốc thực thi. Không phải chứng nhận production.

## Mục tiêu nghiệm thu

Người bán dùng Livento Web để kết nối Facebook, chọn Page được ủy quyền, kiểm tra quyền và đích phát, chuẩn bị KOL AI/sản phẩm, bắt đầu và kết thúc livestream, nhận bình luận đúng phiên và theo dõi trạng thái thật. API, PostgreSQL, worker, AI connector, media và Web phải dùng cùng định danh tenant/connection/session/LiveVideo. Token và stream key chỉ ở backend được mã hóa.

“Đầy đủ Facebook” được quản lý bằng danh mục capability dưới đây. Chỉ đánh dấu một capability hoạt động khi có hợp đồng endpoint/version/quyền, implementation, kiểm thử và quyền Meta thật. API đã ngừng, thị trường không được hỗ trợ hoặc quyền chưa được cấp không được trình bày thành chức năng đang dùng được.

## Thứ tự và phụ thuộc

| Mốc | Backlog | Kết quả phải bàn giao | Phụ thuộc | Điều kiện hoàn tất |
|---|---|---|---|---|
| M0 — Công cụ local | Toolchain | Skill có nguồn/commit/hash, CLI ghim version, helper chạy được, backup và manifest | Không cần Meta | Kiểm tra tính toàn vẹn, metadata skill, smoke test local; không tính tải source là runtime đã hoạt động |
| M1 — Quyền và danh tính Page | FB-00/01 | Grants thực, phân trang Page, task theo Page, reconnect; version được cấu hình rõ | M0 | Không dùng requested scopes làm granted; từ chối cấp một phần không mở nhầm chức năng; test redirect/cursor/code replay/tenant |
| M2 — Bình luận và webhook | FB-02/06/07 | Xác minh chữ ký, mọi entry/change, exact LiveVideo binding, receipt bền, dedupe chung với polling, retry và health | M1 | Không lẫn tenant/Page/phiên; retry sau crash không nói trùng; edit/delete không tạo comment mới; lỗi lưu bền không ACK thành công |
| M3 — Điều khiển LIVE | FB-03/04 | Create/status/end LiveVideo; RTMPS Vault; idempotency/outcome unknown; kết nối egress | M1 | Ownership và permission trước mutation; không retry mù create; không lộ URL bí mật; start/stop lỗi có reconciliation |
| M4 — Web xuyên suốt | FB-05/09 | OAuth/Page selector, quyền còn thiếu, reconnect, live controls, comment health, metric unavailable | M1–3 | OpenAPI và client khớp; đủ loading/empty/error/permission; keyboard/focus; kiểm tra desktop/tablet/mobile |
| M5 — KOL AI và dữ liệu | FB-07/08 | Comment → moderation → catalog/RAG tenant → AI connector → media; retention/revoke/deletion | M2–4 | Chống prompt injection, tenant leak, nói trùng, vượt budget, claim hết hiệu lực; không trộn số mô phỏng vào số thực |
| M6 — Các family Facebook khác | FB-09/10 | Hợp đồng riêng cho posts/media, Insights, Messenger, Catalog, Marketing và CAPI | M1; riêng từng family | Chỉ dùng endpoint còn hỗ trợ, minimal permissions, scope justification, chính sách vùng và quota; chưa có quyền thì unavailable |
| M7 — Vận hành và xét duyệt | FB-06/11 | Dashboard vận hành, cảnh báo/actionable only, DLQ/reconcile, hướng dẫn App Review và rollback | M2–6 | Quota fixture/retry storm/restart/restore; evidence scope; không tự submit/deploy/đổi quyền |
| M8 — Nghiệm thu Page thật | FB-12 | Báo cáo canary có Page/phiên/thời điểm được phép; đo latency/error/lag và chi phí thực | M1–7, cấu hình và quyền Meta | Reconnect → create → media → comments → AI → end; revoke và recovery; chủ Page xác nhận trước public rollout |

M1/M2 là công việc đang ưu tiên. Các mốc sau không tự được đánh dấu xong vì gate unit test của mốc trước pass. Deadline v20 **24/09/2026** cần kiểm tra cấu hình môi trường trước ngày đó; không đợi heartbeat tuần kế tiếp. Nguồn version/deadline: [hồ sơ đã kiểm tra](source-review-2026-09-21.vi.md).

## Danh mục capability và giới hạn

| Family | Hợp đồng cần quản lý | Định hướng Livento | Gate bên ngoài |
|---|---|---|---|
| Facebook Login / Login for Business | OAuth code/state, redirect, granted/declined permissions, data access expiry, revoke | Page connection theo actor/tenant; đăng nhập không đồng nghĩa cấp mọi capability | App configuration, business verification và scope review khi cần |
| Pages và business assets | `/me/accounts`, tasks, Page identity, token lifecycle, business ownership | Chọn và đối soát Page; không mở rộng quyền business chỉ để lấy danh sách Page | Quyền quản trị Page và asset của doanh nghiệp |
| Page subscriptions | `/{page-id}/subscribed_apps`, fields/permissions theo object/version | Reconcile trạng thái subscription và health | Callback HTTPS công khai, Page token và quyền phù hợp |
| Webhooks | Challenge, raw HMAC, tất cả entry/change, durable receipt, ownership, dedupe | Feed/comments trước; mỗi field khác có handler và contract riêng | Subscription field và permission được Meta cho phép |
| LiveVideo | Create/get/end, trạng thái video, RTMPS và thời hạn video | KOL AI phát vào Page; không tự xóa VOD | Eligibility tài khoản/Page, App Review, media canary |
| Live comments / reactions | Polling, webhook feed; SSE chỉ sau khi xác minh riêng | Đúng session, event time, mutation, retry/quota, moderation | Quyền UGC và quyền endpoint thực |
| Posts / media | Feed/post/photo/video publishing, attachments và lifecycle | Adapter riêng, kiểm tra nội dung/ownership trước publish | Quyền publish và hạn mức theo media |
| Page / video Insights | Metric, version, unit, window, delay, missing permission | Số thực có provenance; không suy doanh thu từ views | Quyền analytics và metric còn được hỗ trợ |
| Messenger | PSID/Page mapping, inbound messages, Send API, delivery/read, policy window | Inbox riêng; không tự nhắn người xem vì họ bình luận | `pages_messaging`, review và điều kiện messaging |
| Catalog / product feeds | Catalog/business ownership, item IDs, stock/price source, validation | Catalog Livento là nguồn đã định nghĩa; import/export có đối soát | Commerce eligibility theo business/thị trường |
| Marketing API | Ad account/business identity, campaign/ad set/ad, reporting, budget | Family tách riêng; mọi hành động tạo chi phí vẫn bị khóa theo yêu cầu hiện tại | Ads permissions/access level, ad account và phê duyệt chi phí |
| Conversions API | Event ID, dedupe browser/server, consent, data minimization, retry | Chỉ chuyển sự kiện thật được phép; không chuyển dữ liệu mô phỏng | Dataset/pixel ownership, chính sách dữ liệu và consent |
| Deauthorization / data deletion | Signed request, status URL, revoke và cleanup xuyên pipeline | Dừng collector/dispatch/egress theo chính sách, xóa/ẩn dữ liệu có kiểm chứng | Callback đăng ký trong App Dashboard |
| Personal/professional profile Live | Token/permission/eligibility riêng với Page | Nghiên cứu và adapter riêng; không dùng Page token thay User token | Khả năng API hiện hành và quyền tài khoản thực |
| Groups / Commerce Order Management | Theo dõi sunset; không tạo dependency mới | Groups API đã ngừng; giữ đơn/tồn kho/thanh toán trong Livento | Không hứa có API thay thế khi Meta không cung cấp |

Danh mục này là yêu cầu kiểm chứng, không phải xác nhận mọi family đã triển khai. Instagram và WhatsApp không thuộc phạm vi Facebook hiện tại. URL nghiên cứu phải là nguồn chính chủ; repository cộng đồng chỉ là tín hiệu tìm kiếm, không là authority cho quyền Meta.

## Hợp đồng và quản lý thay đổi

- OpenAPI trong API là authority cho HTTP; Web phải kiểm tra response thực theo cùng field/enum/error semantics. Không tạo DTO mâu thuẫn ở nhiều nơi.
- ID Facebook luôn là string. Tenant/actor do xác thực Livento cung cấp; không tin tenant nằm trong payload Facebook.
- DB migration phải có FK/unique index/retention phù hợp. Không chạy migration trên môi trường thật trong lượt làm local.
- AI upstream chỉ đọc để so hợp đồng. Không sửa `ai-livestream-commerce-vn` hoặc `livento-product-spec`. Tool/source bên ngoài không nhận mã nguồn riêng, hội thoại hoặc dữ liệu khách hàng.
- API capability phải tách `configured`, `granted`, `eligible`, `runtime_available` và trạng thái kiểm chứng; `unknown` không chuyển thành `ready`.
- Test fixture là dữ liệu tổng hợp và phải ghi rõ. Load test local/provider stub không chứng minh quota Meta hoặc throughput production.

## Báo cáo từng mốc

### Tiến độ 22/09/2026

- M0: 376 skill mới, 292 ECC đã kiểm tra/cập nhật resource; 9 CLI và 2 helper có smoke test. [Hồ sơ toolchain](local-toolchain-2026-09-22.vi.md) ghi rõ phạm vi, hash và giới hạn runtime.
- M1 một phần: đọc permissions thực có phân trang, phân trang Page, Page token riêng, tasks và evidence có timestamp; chặn redirect/cursor ngoài endpoint. OpenAPI và Web đã đồng bộ; Web hiển thị thiếu quyền/chưa xác minh và reconnect. Còn granular grants theo Page, data access expiry, quyền bị thu hồi và tương thích App/Login for Business thực.
- M2 một phần: chữ ký raw body; tách mọi entry/change/messaging/standby thành receipt riêng, tối đa 1.000 updates; xác định owner từng Page và giữ ID lớn; retry/rebatch không tạo receipt trùng cho cùng payload sự kiện. Còn subscription reconciliation, exact post/LiveVideo mapping, comment projection và edit/delete. Dedupe receipt chưa thay thế dedupe canonical comment chung với polling.
- Kiểm thử: gate API 14 module (test/vet/build/format/structure/AI contract/OpenAPI bundle) pass; Studio unit/API và production build pass. Test DB cần môi trường riêng có thể được skip trong gate, không coi đó là DB/provider canary thật.
- M8 chờ tài nguyên: chủ ứng dụng xác nhận chưa có App/Page thử nghiệm, sau đó cho phép mở Facebook để tự đăng nhập. [Checklist App/Page](../runbooks/facebook-app-page-setup-vi.md) đã chuẩn bị. Việc mở màn hình đăng nhập không chứng minh đã có App, Page, quyền hoặc livestream.

Mỗi mốc cập nhật đồng thời API/Web: file thay đổi, contract tương ứng, test đã chạy/kết quả, phần chưa kiểm chứng, thao tác còn cần chủ ứng dụng. Không dùng phần trăm hoàn thành không có định nghĩa. Không đánh dấu “kết nối Facebook hoàn tất” khi chưa có canary hợp lệ.

Các thao tác Meta còn phụ thuộc chủ ứng dụng được chuẩn bị thành checklist có thể thực hiện: version đang dùng, App ID/callback, Page/test account, scope approval, business verification và privacy/deletion URLs. Secret phải đặt trong cơ chế cấu hình bảo mật hiện có; không gửi secret vào task.
