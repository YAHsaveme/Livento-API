# LIVENTO Comment Relay Canary And Load Gate

Ngày cập nhật: 2026-08-24

Đây là cổng kiểm chứng cho companion LIVENTO dùng cùng OBS Studio, TikTok
Studio, YouTube Live Control Room hoặc Facebook Live Producer. Probe chỉ gọi API
LIVENTO; không đọc màn hình, không dùng API riêng của nền tảng và không gọi trực
tiếp AI Runtime.

## Bằng chứng bắt buộc

Một lần chạy đạt phải chứng minh:

1. gateway đang hoạt động;
2. owner/admin tạo được grant 15 phút và response có `no-store`;
3. grant xuất hiện trong đúng workspace và phiên;
4. các bình luận synthetic được nhận trong giới hạn tải đã chọn;
5. activity counter của grant được ghi bền và nhìn thấy từ management API;
6. cùng `external_message_id` được xử lý idempotent;
7. grant luôn được thu hồi, kể cả khi probe lỗi hoặc bị ngắt;
8. credential đã thu hồi trả cùng một lỗi `401` chung, không tiết lộ token hết
   hạn, sai hay đã thu hồi;
9. p95 và tỷ lệ lỗi không vượt release threshold.

Probe không in workspace access token hoặc relay credential. Hai giá trị chỉ tồn
tại trong bộ nhớ tiến trình. Dùng một workspace staging và một phiên test riêng,
không dùng phiên đang phát cho khách hàng.

## Chế độ plan không thay đổi hệ thống

```powershell
.\scripts\production\Invoke-LiventoCommentRelayCanary.ps1 `
  -TenantID "workspace-staging-id" `
  -SessionID "00000000-0000-4000-8000-000000000001"
```

Plan biên dịch probe và xác minh cấu hình nhưng không gọi API.

## Canary staging

Canary gửi 3 bình luận với concurrency 1, tối đa 2 request/giây, p95 không quá
1.500 ms và không chấp nhận request lỗi.

```powershell
.\scripts\production\Invoke-LiventoCommentRelayCanary.ps1 `
  -TenantID "workspace-staging-id" `
  -SessionID "session-staging-id" `
  -ApiBaseURL "https://api-staging.livento.me/api/v1" `
  -TargetEnvironment Staging `
  -Profile Canary `
  -Execute
```

Wrapper hỏi access token owner/admin bằng prompt ẩn nếu biến process
`LIVENTO_COMMENT_RELAY_ACCESS_TOKEN` chưa có.

## Baseline load staging

Baseline gửi 300 bình luận với concurrency 4 và target 10 request/giây. Ngưỡng
release mặc định là p95 không quá 750 ms và error rate không quá 1%. Mức tải này
nằm dưới rate limit mặc định của một grant; nó đo đường ingest ổn định chứ không
cố tình tạo tấn công từ chối dịch vụ.

```powershell
.\scripts\production\Invoke-LiventoCommentRelayCanary.ps1 `
  -TenantID "workspace-staging-id" `
  -SessionID "session-staging-id" `
  -ApiBaseURL "https://api-staging.livento.me/api/v1" `
  -TargetEnvironment Staging `
  -Profile Baseline `
  -Execute
```

Lưu lại commit SHA, thời gian chạy, p50/p95/p99, error rate, ECS task count,
PostgreSQL connections, Redis latency và consumer lag. Không lưu request body,
Authorization header hay ảnh DevTools chứa credential.

## Production canary

Production chỉ cho phép profile Canary, tối đa 10 message và 5 request/giây.
Phải có `-AllowProduction`; probe còn yêu cầu xác nhận thứ hai trong bộ nhớ. Chỉ
chạy trên phiên release-test cô lập sau khi owner phê duyệt.

```powershell
.\scripts\production\Invoke-LiventoCommentRelayCanary.ps1 `
  -TenantID "workspace-release-test-id" `
  -SessionID "session-release-test-id" `
  -ApiBaseURL "https://api.livento.me/api/v1" `
  -TargetEnvironment Production `
  -Profile Canary `
  -AllowProduction `
  -Execute
```

Không chạy Baseline trên production. Kiểm thử giới hạn `429`, burst hoặc soak
phải thực hiện trong staging riêng và có giám sát database, Redis, Kafka cùng
rollback owner.

## Điều kiện phát hành

- Canary và Baseline staging đều trả exit code 0.
- Grant canary có `revoked_at` sau khi chạy và không còn grant tạm hoạt động.
- Không có phản hồi synthetic đi ra destination thật.
- Không có credential hoặc nội dung khách hàng trong log/trace.
- Alarm, dashboard và trace cùng release SHA cho phép truy ngược request lỗi.

Nếu probe bị kill trước cleanup, vào Studio bằng đúng workspace, mở **Điều khiển
nâng cao** → **Kết nối bình luận máy tính** và thu hồi grant có nhãn
`LIVENTO comment relay canary` trước khi chạy lại.
