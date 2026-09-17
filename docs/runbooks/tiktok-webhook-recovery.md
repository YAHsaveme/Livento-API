# TikTok webhook recovery

Worker trong platform-connector-service xử lý lại các webhook TikTok đã xác minh và được lưu tại platform_webhook_events. Không tạo bài đăng mới hoặc bắt đầu LIVE. TikTok Shop dùng hợp đồng khác và chưa được worker này tiếp nhận.

## Cấu hình và trạng thái

Cần migrations 000033, 000036 và 000037 đã áp dụng cho bản có publication ledger; không sửa hoặc chạy lại lịch sử migration để bật worker. Các giá trị mặc định:

| Cấu hình | Mặc định |
|---|---|
| TIKTOK_WEBHOOK_RECOVERY_ENABLED | true |
| TIKTOK_WEBHOOK_RECOVERY_POLL_INTERVAL | 2s |
| TIKTOK_WEBHOOK_RECOVERY_BATCH_SIZE | 8 |
| TIKTOK_WEBHOOK_RECOVERY_MAX_ATTEMPTS | 12 |

Worker lấy từng event bằng FOR UPDATE SKIP LOCKED, cấp claim token mới và lease 30 giây. Action có timeout 20 giây; cập nhật trạng thái có timeout riêng 2 giây. Crash sau khi claim được khôi phục sau khi lease hết hạn. Claim cũ không thể đánh dấu claim mới hoàn thành. Lỗi lên lịch lại từ 5 giây, tăng gấp đôi, tối đa 1 giờ. Sau giới hạn số lần, event vẫn ở failed để điều tra, không bị xóa. Provider redelivery vẫn có thể kích hoạt xử lý lại ngoài ngân sách tự quét này.

/readyz trả 503 khi worker đã bật nhưng chưa quét thành công hoặc truy vấn claim lỗi. Một sự kiện lỗi không làm cả service mất readiness. Khi dừng service, worker nhận hủy và được chờ cùng thời hạn shutdown. Có thể tắt worker bằng biến ENABLED trong một bản cấu hình được review; webhook callback đồng bộ vẫn giữ hành vi hiện tại.

## Đúng tenant và thứ tự nghiệp vụ

Minis chỉ cập nhật đơn đã lưu, khớp order_id, trade_order_id, tenant, connection, platform và sandbox. Callback thiếu mapping được giữ để retry; không tự tạo đơn hoặc cấp quyền lợi. Refund không tạo thời điểm fulfillment, và payment trễ không đảo REFUNDED/PARTIAL_REFUND. Giao hàng và entitlement transaction vẫn cần triển khai riêng.

Authorization removed so sánh create_time với authorization_granted_at_unix của lần OAuth gần nhất trong cùng câu UPDATE. Xóa cả token cũ và cipher của các kết nối TikTok còn thuộc lần cấp quyền bị thu hồi; không cần đọc/giải mã token. Grant mới hơn được giữ. Kết nối legacy chưa có grant time dùng created_at; tái cấp quyền để có mốc chính xác.

GET readiness với connection_id trả webhook_activity theo tenant/account đã kiểm tra. Các số đếm bao gồm record còn giữ trong inbox, không phải số người xem, doanh thu hay số đơn. Event chưa hỗ trợ có thể đã được tiếp nhận và đánh dấu processed nhưng chưa có projection nghiệp vụ. UI tại Kênh bán hàng → Nội dung TikTok → Cập nhật tự động từ TikTok hiển thị số đếm/thời điểm, không trả raw payload, token hoặc lỗi DB.

Lần ghi refresh token còn ràng buộc tenant/platform/external account và phiên bản dòng PostgreSQL đã đọc. Revocation, reconnect hoặc một lần ghi mới hơn làm snapshot cũ không còn hợp lệ; stale refresh không khôi phục credential. Scope mới được lưu cùng token, và được đọc lại khi tính readiness. Refresh hiện dùng transaction advisory lock theo tenant/connection và đọc lại token sau khi lấy khóa; nhiều replica dùng chung kết quả đã commit. Revoke không chờ khóa refresh và vẫn làm snapshot đang gia hạn mất hiệu lực. Phiên bản dòng chỉ dùng trong vòng đời một request, không làm định danh lâu dài: [PostgreSQL System Columns](https://www.postgresql.org/docs/16/ddl-system-columns.html).

## Điều tra

1. Kiểm tra /readyz và log error_kind=webhook_recovery_database nếu worker không quét được.
2. Kiểm tra event_id, attempt và automatic_retries_exhausted trong log. Tránh sao chép raw body hoặc credential vào ticket.
3. Với Minis thiếu mapping, đối chiếu đơn prepayment bằng cặp ID và môi trường sandbox; không gán tenant theo dữ liệu do browser đưa lên.
4. Sửa nguyên nhân, sau đó dùng quy trình replay có review. Giao diện operator replay/quarantine chưa được triển khai; không cung cấp nút giả cho người bán.

HTTP callback hiện vẫn thử side effect trước ACK. Tối ưu ACK chỉ sau persist, projection Content Posting, Shop receiver, jitter, dead-letter UI và reconciliation API còn trong backlog T04/T08/T11. Không gọi trạng thái worker healthy là proof webhook TikTok đang gửi thật.

## Kiểm thử cục bộ

Suite repository đọc LIVENTO_WEBHOOK_TEST_DATABASE_URL và chỉ chấp nhận database tên livento_webhook_test trên localhost hoặc 127.0.0.1. Dùng một PostgreSQL disposable, không trỏ vào database khách hàng. Mỗi test tạo và dọn schema riêng, áp dụng migration webhook thật 000006/000033 với bảng prerequisite tối thiểu.

```powershell
go test ./cmd/platform-connector-service/internal/repository -run TestPostgresTikTok -v
go test ./cmd/platform-connector-service/... ./pkg/tiktok/...
go vet ./cmd/platform-connector-service/... ./pkg/tiktok/...
```

Khi không có biến test database, suite PostgreSQL báo skip. Ghi rõ skip so với pass trong báo cáo. Lần xác minh 11/09/2026 đã chạy trên PostgreSQL 16 cục bộ, không phải TikTok production hoặc toàn bộ Compose.


## OAuth state migration

Áp dụng migration 000035 trước backend mới, sau đó cập nhật Web. Yêu cầu OAuth đã bắt đầu trên bản cũ phải được khởi tạo lại từ Studio. Nếu bảng không tồn tại hoặc database lỗi, backend không đổi code với provider. Không sửa consumed_at để thử lại một callback. Nếu có timeout sau exchange, kiểm tra danh sách kết nối trước khi bắt đầu yêu cầu mới.

Rollback ứng dụng về phiên bản tương thích trước khi chạy down migration; không xóa bảng khi backend mới còn nhận lưu lượng OAuth. Down migration chỉ dành cho quy trình rollback đã kiểm soát. Không cần thay đổi schema hay mã nguồn trong ai-livestream-commerce-vn.


## Vận hành refresh đồng thời

Không cần migration bổ sung cho transaction advisory lock. Tiếp tục triển khai migration OAuth state 000035 trước backend. Theo dõi thời gian chờ lấy connection, chờ khóa và lỗi refresh theo provider; không log giá trị token. Một lần chờ khóa có hạn 35 giây, công việc sau đó tối đa 35 giây, idle transaction timeout 40 giây. Không tăng timeout tùy tiện để che pool saturation.

Nếu provider đã đổi refresh token nhưng database commit hoặc process thất bại, không khẳng định thao tác chưa xảy ra. Kiểm tra trạng thái kết nối và cấp quyền lại khi token đã mất hiệu lực; khóa database không tạo transaction phân tán với TikTok. Ngắt trình duyệt thông thường sau khi lấy khóa vẫn cho phép backend lưu kết quả với deadline hữu hạn.

Chạy `go test ./cmd/platform-connector-service/internal/repository -run TestPostgresTokenRefresh -count=1 -v` với biến database disposable đã nêu ở trên để xác minh đồng thời, revoke, cancellation, mã hóa và pool một connection. Thiếu biến database là skip, không phải pass tích hợp.


Năm sự kiện Content Posting đã có projection vào lịch sử xuất bản, bao gồm trạng thái và thay đổi quyền công khai của từng post_id. Mapping theo receipt/account; sự kiện đến trước receipt được recovery xử lý lại. Xem [Publication ledger](tiktok-publication-ledger.md). Các sự kiện ngoài nhóm được hỗ trợ vẫn có thể chưa có projection.
