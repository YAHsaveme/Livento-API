# TikTok Display API trong Livento

## Phạm vi và quyền

Dùng TikTok for Developers Display API, không dùng scraper hoặc token TikTok Shop/Business. List Videos trả video công khai của người dùng đã ủy quyền; Query Videos kiểm tra video thuộc người dùng và có thể làm mới URL ảnh bìa. Cả hai cần video.list. Xác minh app/product/scope trong portal và thực hiện OAuth bằng tài khoản test được phép trước production.

Studio chỉ xin video.list khi owner/admin chọn Cấp quyền xem video; giữ các granted scopes đang có để không vô tình bỏ quyền đăng. Viewer đọc danh sách và làm mới metadata sau khi tài khoản đã cấp quyền, không có nút cấp quyền. Kết nối/readiness tiếp tục dùng PostgreSQL và token mã hóa hiện có; không có migration Display riêng và không sửa dự án AI.

Nguồn đối chiếu ngày 13/09/2026: [List Videos](https://developers.tiktok.com/docs/en/tiktok-api-v2-video-list), [Query Videos](https://developers.tiktok.com/docs/en/tiktok-api-v2-video-query), [Video Object](https://developers.tiktok.com/docs/en/tiktok-api-v2-video-object). URL ảnh bìa có hạn dùng; khách hàng có thể dùng Cập nhật video để lấy thông tin mới.

## Hợp đồng Livento

Tiền tố `/api/v1/workspaces/{tenantID}/platforms/tiktok/connections/{connectionID}`:

| Route | Hành vi |
|---|---|
| GET /videos?cursor=... | Đọc tối đa 20 video, trả videos/has_more/cursor; trang đầu không gửi cursor tùy chọn cho TikTok |
| POST /videos/query | Thao tác đọc với body video_ids gồm 1–20 chuỗi ID; làm mới các video đã chọn |
| GET readiness cấp workspace | can_read_public_videos theo cấu hình, trạng thái connection và grant video.list |

Kiểm tra token theo tenant/connection/platform/external identity trước khi gọi provider và scope theo token sau refresh. TikTok xác minh ownership của video query; backend còn từ chối video ngoài danh sách ID yêu cầu trong response. Cursor và ID ở biên Web là chuỗi; các counter cũng là chuỗi để tránh mất độ chính xác số nguyên lớn. Counter không được TikTok trả về được bỏ trống và UI ghi Chưa có dữ liệu; khác với số 0 thật.

HTTP 403 TIKTOK_VIDEO_LIST_SCOPE_REQUIRED yêu cầu cấp thêm quyền; 429 TIKTOK_RATE_LIMITED yêu cầu thử sau; 502 TIKTOK_DISPLAY_UNAVAILABLE giữ thông báo lỗi, không biến thành danh sách giả hoặc rỗng. Lỗi authorization 401 dùng luồng kết nối lại hiện có. Provider non-2xx, thiếu envelope hoặc cursor không tiến không được xem là thành công.

## UI, dữ liệu và vận hành

Nội dung TikTok → Video công khai trên TikTok mở theo nhu cầu. Có tải lại danh sách, phân trang và cập nhật từng video. Danh sách không lưu vào sessionStorage, không tạo bản sao video/metrics trong database và không suy diễn thành chuỗi thời gian analytics. Không tự download video hoặc tái dùng nội dung đó cho AI. Backend giữ credential và dùng tài khoản đã được chọn; không chuyển credential sang browser hoặc AI.

UI chỉ mở share link HTTPS thuộc TikTok và tải cover từ các CDN đã cho phép; không render embed_html. URL không hợp lệ hoặc ảnh bìa lỗi hiển thị placeholder. Query không còn trả một video thì loại khỏi danh sách hiện tại với thông báo rõ. Đóng/mở hoặc đổi account không để kết quả request cũ ghi lên trạng thái mới. Không polling Display API liên tục; tải khi mở và thao tác đọc do người dùng chọn.

Triển khai API trước Web để có route mới. Rollback Web bỏ mục thư viện, backend có thể giữ route đọc; không có rollback dữ liệu mới. Chưa có canary với tài khoản TikTok thật; kết quả local không chứng minh app đã được cấp Display API hoặc mọi video đều truy cập được.

## Kiểm chứng

Tests SDK: route/header/body, trường chọn, số nguyên lớn, HTTP false-success, error envelope, cursor vòng lặp, query response chứa ID không được yêu cầu, trang đầu bỏ cursor. Tests usecase: thiếu scope, sai tenant/platform, cursor/ID sai không gửi credential, counter thiếu khác số 0 và mapping lỗi quota/authorization. Tests frontend: routing tenant/account, cursor/ID/counter chuỗi, URL nguy hiểm bị loại và cấp thêm quyền không bỏ grant cũ.

Browser fixture tại `/tests/fixtures/tiktok-publishing.html` dùng API giả lập: phân trang hai trang, video biến mất sau Query, quota, rỗng, thiếu scope, viewer và đóng/mở trong lúc chờ 1.2 giây. 360/768/1440 px không tràn ngang, nút tối thiểu 44 px. Counter dài có hàng riêng; chưa có ảnh bìa thật hoặc mở share URL thật trong QA này.


Kết quả gate cuối: 14 module backend qua structure/format, AI contracts, OpenAPI runtime, test/vet/build. 45 frontend unit/API tests, TypeScript/build/PWA và parse OpenAPI local qua. Chặng Display không thay đổi SQL; gate này không bật PostgreSQL integration fixture. Các kiểm thử PostgreSQL về ledger/webhook đã chạy riêng ở chặng trước và không được dùng để khẳng định Display production đã hoạt động.
