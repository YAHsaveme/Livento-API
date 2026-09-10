# First-party Web Traffic Analytics

Livento thu thập dữ liệu traffic bằng Analytics Service và ClickHouse của chính hệ thống. Không nhúng SDK analytics bên thứ ba, không fingerprint thiết bị và không dùng dữ liệu mẫu trong báo cáo production.

## Hợp đồng KPI

| KPI | Định nghĩa |
| --- | --- |
| Người truy cập | Số HMAC visitor khác nhau trong khoảng thời gian. Cookie ngẫu nhiên chỉ tồn tại ở trình duyệt; ClickHouse chỉ nhận HMAC. |
| Phiên truy cập | Số session UUID khác nhau. Frontend mở phiên mới sau 30 phút không hoạt động. |
| Lượt xem trang | Số sự kiện page_view hợp lệ. Mỗi navigation chỉ gửi path, không gửi query hoặc fragment. |
| Lượt nhấp | Số sự kiện click trên link hoặc control có key ngữ nghĩa. Không gửi nội dung text của phần tử. |
| Phiên tương tác | Số phiên có ít nhất một click. |
| Tỷ lệ tương tác | engaged_sessions / sessions * 100. |
| Tần suất | Phân phối người truy cập theo 1 phiên, 2-3 phiên, 4+ phiên; đồng thời có trung bình phiên trên visitor. |
| Người quay lại | Visitor có nhiều hơn một session trong khoảng báo cáo. |

Kết quả chỉ đại diện cho người dùng đã chấp thuận first-party analytics. Trường source=first_party_consent giúp dashboard không diễn giải số liệu này như toàn bộ traffic.

## Bảo vệ dữ liệu

- Không ghi raw IP, user-agent, email, số điện thoại, nội dung form, access token, query string hoặc URL fragment.
- livento_analytics_consent và livento_analytics_id là cookie HttpOnly, SameSite=Lax; production bắt buộc Secure.
- Trình duyệt có Sec-GPC: 1 hoặc DNT: 1 không được thu thập, kể cả khi local preference cũ là granted.
- Event ID là UUID và bảng dùng ReplacingMergeTree để retry không làm tăng KPI.
- Public ingestion gắn cố định vào tenant/site từ cấu hình backend; client không được chọn tenant.
- Origin phải khớp chính xác allowlist; body tối đa 32 KiB; batch tối đa 20 sự kiện; Nginx và Redis đều rate-limit.
- TTL dữ liệu dùng ANALYTICS_FACT_RETENTION_DAYS. Cookie visitor mặc định 90 ngày và có thể rút ngắn.

## Kích hoạt

1. Tạo một workspace thật để sở hữu báo cáo website; ghi ID vào ANALYTICS_WEB_TRAFFIC_TENANT_ID.
2. Tạo salt riêng ít nhất 32 byte. Không dùng lại JWT secret hoặc viewer salt. PowerShell:

       [Convert]::ToBase64String([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))

3. Lưu salt vào secret manager dưới tên ANALYTICS_WEB_TRAFFIC_VISITOR_HASH_SALT.
4. Khai báo exact HTTPS origins trong ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS.
5. Giữ ANALYTICS_WEB_TRAFFIC_RATE_LIMIT_FAIL_CLOSED=true và ANALYTICS_WEB_TRAFFIC_SECURE_COOKIE=true ở production.
6. Đặt ANALYTICS_WEB_TRAFFIC_ENABLED=true, triển khai migration ClickHouse 000011, rồi restart Analytics Service.
7. Đăng nhập bằng thành viên của workspace báo cáo và mở module Kết quả để xác nhận endpoint trả dữ liệu thật.

Nếu tenant, site, salt, origin hoặc giới hạn không hợp lệ, Analytics Service chủ động từ chối khởi động khi tính năng được bật.

## Endpoint

- POST /api/v1/analytics/web-traffic/consent: nhận granted hoặc denied; denied xóa visitor cookie.
- POST /api/v1/analytics/web-traffic/events: nhận batch đã consent. Chưa consent hoặc DNT/GPC trả 204.
- GET /api/v1/workspaces/{tenantID}/analytics/web-traffic: báo cáo đã xác thực và kiểm tra tenant.

Ví dụ kiểm tra consent:

    POST /api/v1/analytics/web-traffic/consent
    Origin: https://livento.vn
    Content-Type: application/json

    {"status":"granted"}

## Kiểm tra sau triển khai

1. Mở DevTools, xác nhận chưa có request events trước khi consent.
2. Chọn “Chỉ cookie cần thiết”, xác nhận visitor cookie bị xóa và không có event mới.
3. Chọn cho phép, điều hướng giữa các trang và click CTA; body chỉ chứa key/path đã chuẩn hóa.
4. Gửi lại cùng event ID và xác nhận báo cáo không tăng sau ClickHouse merge; truy vấn API dùng FINAL.
5. Bật GPC hoặc DNT, xác nhận endpoint trả 204 và ClickHouse không có event mới.
6. Thử origin lạ, body lớn hơn giới hạn và batch hơn 20 sự kiện; mong đợi lần lượt 403, 413, 400.
7. Kiểm tra dashboard trên desktop, tablet và mobile; trạng thái chưa cấu hình phải hiển thị “chưa có dữ liệu”, không thay bằng số mẫu.

## Rollback

Đặt ANALYTICS_WEB_TRAFFIC_ENABLED=false để tắt route ingestion/report mà không xóa dữ liệu. Frontend collector tự bỏ qua lỗi endpoint và không ảnh hưởng luồng Studio. Chỉ chạy migration down sau khi đã hết thời hạn rollback và xác nhận không cần giữ báo cáo.
