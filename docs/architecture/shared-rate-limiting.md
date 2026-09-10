# Giới hạn lưu lượng dùng chung của Livento

Ngày cập nhật: 2026-08-26

## Mục tiêu

Một quota nằm trong bộ nhớ của từng process sẽ bị nhân lên theo số replica. Livento
vì vậy dùng Redis làm bộ đếm nguyên tử cho lớp bảo vệ HTTP chung của
`auth-service`, `customer-service` và `moderation-service`. Mọi replica cùng dùng
một namespace và một cửa sổ quota nên scale ngang không làm tăng giới hạn logic.

Đây là lớp chống lạm dụng thô ở biên dịch vụ, không thay thế quota nghiệp vụ,
entitlement theo gói, WAF, chống DDoS của Cloudflare/AWS hoặc giới hạn riêng của
nhà cung cấp.

## Luồng quyết định

1. `TrustedRealIP` chuẩn hóa địa chỉ client từ ranh giới Cloudflare đã tin cậy.
2. Middleware ưu tiên tenant/user đã được middleware xác thực ghi vào context.
3. Khi chạy trước route authentication, middleware bỏ qua hoàn toàn bearer token
   chưa xác minh và dùng địa chỉ client. Client không thể đổi token giả để tạo
   bucket mới.
4. Scope và identity được SHA-256 trước khi thành Redis key; token, tenant ID,
   user ID và IP không xuất hiện dạng rõ trong key.
5. Lua thực hiện `INCR`, thiết lập/khôi phục TTL và đọc `PTTL` trong một thao tác
   nguyên tử.
6. Response công bố `RateLimit-Limit`, `RateLimit-Remaining`,
   `RateLimit-Reset` theo số giây còn lại và `Retry-After` khi trả 429.

Các endpoint `/healthz`, `/readyz` và `/metrics` không tiêu thụ quota. Readiness
của ba dịch vụ vẫn ping Redis trực tiếp, vì một replica không thể thực thi chính
sách production khi kho quota dùng chung mất kết nối.

## Chế độ lỗi

- Production và ECS/free-preview: bắt buộc fail closed. Redis quota lỗi thì API
  nghiệp vụ trả 503 có mã `RATE_LIMIT_STORE_UNAVAILABLE` và không chạy handler.
- Development: mặc định fail open và có thể dùng limiter trong process để giữ
  vòng lặp local đơn giản. Có thể bật fail closed để kiểm thử.
- `LoadHTTPServerConfig` luôn ép fail closed khi `APP_ENV=production`, kể cả biến
  môi trường bị đặt nhầm thành `false`.

## Phạm vi có chủ đích

`platform-connector-service` chưa dùng quota toàn cục 300 request/phút. Webhook
nhà cung cấp thường đi qua IP dùng chung, còn comment realtime có lưu lượng rất
khác API điều khiển; áp cùng một bucket có thể chặn callback hợp lệ. Dịch vụ này
giữ limiter Redis theo capability cho comment relay, xác minh chữ ký, idempotency
và các quota theo route. Mỗi adapter mới phải chọn identity sau xác thực và quota
riêng trước khi production, không được mặc định kế thừa bucket người dùng.

## Xác minh phát hành

- Chạy `go test ./...` cho `pkg`, `auth-service`, `customer-service` và
  `moderation-service`.
- Chạy `go test ./contract` để khóa Lua atomic, hashing, fail-closed, readiness và
  bề mặt cấu hình.
- Chạy `scripts/production/Test-LiventoProductionReadiness.ps1 -SkipRemote`.
- Trong staging, gửi cùng một identity luân phiên qua ít nhất hai replica. Tổng số
  response thành công trong một cửa sổ không được vượt quota; response kế tiếp
  phải là 429 với `Retry-After` và reset theo số giây.
- Dừng Redis staging có kiểm soát: API nghiệp vụ phải trả 503, `/healthz` vẫn sống
  và `/readyz` phải báo chưa sẵn sàng. Khôi phục Redis rồi xác minh replica tự trở
  lại ready mà không restart bắt buộc.

Không thực hiện thử lỗi Redis hoặc load test trực tiếp trên phiên production có
khách hàng.
