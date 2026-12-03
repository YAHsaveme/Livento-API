# Chuẩn bị Meta App và Page thử nghiệm cho Livento

Ngày kiểm tra: **22/09/2026, Asia/Saigon**. Chủ ứng dụng xác nhận **chưa có App/Page thử nghiệm**. Chưa tạo App, Page, callback công khai hoặc quyền trên Meta trong lượt này. Checklist là điều kiện trước canary; không phải xác nhận đã kết nối thật.

## 1. Tạo tài nguyên thử nghiệm dưới quyền chủ ứng dụng

- Chủ ứng dụng đăng ký tài khoản developer và tạo App trong Meta for Developers. Chọn use case phục vụ Page; đối chiếu khả năng thêm Live Video trong Dashboard. Tài liệu hiện liệt kê `Manage everything on your Page` và `Access the Live Video API`; use case không tương thích sẽ bị khóa. Không chọn đăng nhập người dùng thông thường rồi mặc định có quyền quản lý Page.
- Ghi App ID, chủ sở hữu, use case và môi trường vào hồ sơ cấu hình nội bộ. Liên kết business portfolio phù hợp trước khi truy cập dữ liệu doanh nghiệp khách hàng; hoàn thành các yêu cầu verification/review mà Dashboard áp dụng.
- Chủ Page chuẩn bị Page do mình có quyền quản trị để kiểm thử. Dùng người thử nghiệm/role hợp lệ theo Dashboard. Page mới chưa chắc đủ điều kiện Live; cần kiểm tra eligibility riêng trước bước phát.

Nguồn: [Meta — Create an App](https://developers.facebook.com/documentation/development/create-an-app), kiểm tra 22/09. Use case quyết định bộ permission/product được thêm; không thể suy quyền runtime từ tên use case. Từ 2026-12-03 OAuth Livento xin thêm `business_management`: Meta không trả Page gắn với Business Portfolio qua `/me/accounts` nếu thiếu quyền này (Page doanh nghiệp sẽ báo 0 Page). Quyền này không nằm trong danh sách quyền bắt buộc khi live/đọc bình luận; ở Standard Access chỉ người có vai trò trong App được cấp, khách thật cần Advanced Access (App Review + Business Verification). Việc hỗ trợ Login for Business/configuration ID cần được đối chiếu với App thực trước nghiệm thu M1.

## 2. Đối chiếu địa chỉ callback và cấu hình backend

| Thành phần | Giá trị/hành vi trong source hiện tại | Việc cần chuẩn bị |
|---|---|---|
| Redirect OAuth | `{STUDIO_ORIGIN}/platforms/oauth/callback` | Đăng ký đúng URL trong App; origin phải nằm trong `PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS` |
| Bắt đầu OAuth | `POST /api/v1/workspaces/{tenantID}/platforms/facebook/oauth/authorize` | Người dùng Livento đăng nhập, role owner/admin đúng tenant |
| Đổi code | `POST /api/v1/workspaces/{tenantID}/platforms/facebook/oauth/token` | Code/state một lần, cùng redirect URI và actor/tenant |
| Callback webhook | `GET/POST {CONNECTOR_PUBLIC_ORIGIN}/api/v1/webhooks/facebook` | HTTPS hợp lệ, proxy chuyển nguyên raw body và header chữ ký; không trỏ callback Meta vào localhost |
| Xác minh callback | `hub.mode=subscribe`, `hub.verify_token`, `hub.challenge` | `FACEBOOK_WEBHOOK_VERIFY_TOKEN` phải khớp; đây là verify token riêng, không phải Page token |
| App credentials | `FACEBOOK_APP_ID`, `FACEBOOK_APP_SECRET` | Secret manager/backend; không đặt vào biến `VITE_*`, Git, ảnh hoặc task |
| Phiên bản Graph | `FACEBOOK_GRAPH_API_VERSION` được pin rõ | Đối chiếu reference/changelog và App webhook version; không dùng endpoint không version |
| Bảo vệ credential | `PLATFORM_TOKEN_ENCRYPTION_KEY`, `PLATFORM_OAUTH_STATE_SECRET` | Khóa hợp lệ theo cấu hình hiện có; không dùng secret Meta thay khóa mã hóa/token state |

Các đường dẫn trên lấy từ router connector và client Studio, không đoán domain production. Chưa có domain staging được chủ môi trường xác nhận nên chưa thể cấu hình callback thật. Không tự mở tunnel hoặc deploy.

## 3. Quyền, Page token và subscription

1. OAuth hiện yêu cầu `business_management`, `pages_show_list`, `pages_read_engagement`, `pages_read_user_content`, `pages_manage_metadata`, `pages_manage_posts`. Ghi rõ mục đích và dependency từng quyền trong hồ sơ App Review. Bộ quyền sẽ được điều chỉnh theo App/use case thực, không thêm Messenger/Ads chỉ để thử Page.
2. Backend đọc `/me/permissions`, giữ granted/declined/expired, rồi phân trang `/me/accounts`. Page token lưu mã hóa; Page tasks và thời điểm kiểm tra đi kèm connection. Snapshot user permissions không chứng minh granular Page grants, App Review, data access expiry hoặc eligibility Live.
3. Cấu hình sản phẩm Webhooks cho object Page và những field thực sự dùng. Xác minh challenge thành công, sau đó đăng ký App trên **từng Page** bằng `/{page-id}/subscribed_apps`. Cấu hình callback App đơn thuần chưa đủ để nhận sự kiện Page.
4. Tài liệu Pages yêu cầu Page token, task phù hợp và `pages_manage_metadata`/`pages_show_list` cho feed; messages cần quyền/task riêng. Ghi kết quả GET subscription và POST thay đổi trong hồ sơ nghiệm thu. Backend reconciliation tự động vẫn nằm ở FB-02; chưa có công cụ local nào tự thay subscription của Page thật.

Nguồn: [User permissions](https://developers.facebook.com/docs/graph-api/reference/user/permissions/) và [Webhooks for Pages](https://developers.facebook.com/docs/graph-api/webhooks/getting-started/webhooks-for-pages), kiểm tra 22/09. Thao tác thêm subscription/quyền thực hiện khi chủ App/Page đã cho phép; không gửi token vào task hoặc URL chụp màn hình.

## 4. Chạy canary theo các cổng riêng

| Cổng | Bằng chứng cần giữ | Không được coi là đã chứng minh |
|---|---|---|
| OAuth | Kết nối/reconnect Page đúng tenant, cấp thiếu quyền, nhiều Page, hết hạn/code replay | OAuth thành công không chứng minh Live |
| Webhook | Challenge; chữ ký đúng/sai; batch nhiều Page; retry sau lỗi DB; event ID đã che dữ liệu | Callback test trên Dashboard không chứng minh subscription Page hay comment → AI |
| Subscription | App đúng, Page đúng, field đúng; mất quyền/reconnect có reconciliation | Token tồn tại không chứng minh field được đăng ký |
| LiveVideo | Create/status/end có ledger; Page/LiveVideo mapping chính xác | HTTP 200 từ API không chứng minh media đang lên sóng |
| RTMPS/media | Vault/egress, audio/video thực, trạng thái lỗi/stop/recovery | Stream key không được xuất ra browser/log |
| Comment/AI | Comment đúng phiên, dedupe polling/webhook, edit/delete, moderation và phản hồi có budget | Dữ liệu mẫu local không phải dữ liệu khách hàng thật |
| Privacy/revoke | Ngừng đọc/phát/AI theo policy, xóa dữ liệu và callback trạng thái được kiểm chứng | Chưa có callback deletion/revoke hoàn chỉnh thì không ghi là đạt |

Hiện chỉ kiểm thử local bằng provider fixture. FB-02 projection, FB-04 LiveVideo, FB-07/08 xuyên AI/privacy và canary chưa hoàn tất. Giữ collector/review flag theo trạng thái thực; không đặt `*_APP_REVIEW_APPROVED=true` để bỏ qua điều kiện.

## 5. Hồ sơ bàn giao khi tài nguyên đã sẵn sàng

Ghi App ID và Page ID nội bộ, người phụ trách, use case, Graph/subscription version, quyền/Advanced Access đã cấp, trạng thái business verification, callback/redirect đã đăng ký, thời điểm canary và các bằng chứng đã loại secret/PII. Chỉ cần thông báo trạng thái sẵn sàng trong task; không gửi App Secret, User/Page token hoặc stream URL.

Theo [hồ sơ version](../architecture/source-review-2026-09-21.vi.md), v20 có deadline **24/09/2026**. Nếu có môi trường cũ bên ngoài workspace, chủ môi trường cần xác nhận version trước deadline; việc chưa có App thử nghiệm không chứng minh không tồn tại cấu hình cũ ở môi trường khác.
