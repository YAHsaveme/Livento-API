# Pricing packs — implementation / local verification

## Hiện trạng đã đọc

Customer-service có catalog plan/topup, checkout PayOS, settlement chống lặp theo
order, grant worker với key cố định, và lịch sử đơn. Usage-service giữ ledger ms,
chứng cứ tính phí, lease, start/estimate và cơ chế cạn credit. Admin đã có lệnh
cấp credit bền vững với dispatch/reconcile. Gói nạp cũ không hết hạn.

## Kết quả

- Migration mới 000089; không sửa migration cũ hay xóa ledger/đơn cũ.
- Bốn gói trả phí đúng giá; Free không bán. Cụm “5 gói bán” trong brief được hiểu
  là bốn gói trả phí và một trial quản trị cấp.
- Hạn được chốt tại checkout, tính từ paid_at; retry giữ nguyên key và mốc hạn.
- Lô FEFO theo các khoảng billable thực, tách tại thời điểm hết hạn; correction
  trở về đúng hạn lô. Credit cũ được giữ không hạn. Summary, availability, start,
  lease và email cảnh báo số dư cùng dùng lô chưa hết hạn.
- Trial 10 phút, hằng số mặc định 14 ngày, bắt đầu tại dispatch đầu tiên; admin
  có thể đặt expires_at. Lệnh nháp và reconcile không làm dịch mốc hạn.
- JSON và thứ tự rollout: [contract](../contracts/credit-packs-v1.md).

## Kiểm tra thực sự đã chạy

- Go customer-service, usage-service, platform-admin-service: **1.553 pass,
  0 fail, 101 skip**, tính cả subtest. Database thử riêng tại 127.0.0.1:55432;
  usage role NOSUPERUSER/NOBYPASSRLS. Không kết nối 5432.
- Toàn bộ 89 up migrations chạy thành công trên database thử mới. Bộ test
  Postgres xác nhận snapshot giá/hạn, webhook lặp, lịch sử gói vô hiệu hóa,
  FEFO, hết hạn giữa phiên, credit cũ, correction và trial/override.
- Sau các sửa cuối, chạy lại domain/usecase liên quan và trial/override:
  pass, không có fail. Các skip là suite cần biến môi trường riêng chưa bật
  (M4 restricted-role và một số notification/export/HTTP fixture).
- Gofmt và git diff --check qua. Cache Go chuyển ra ngoài repo vì cache mặc
  định không có quyền ghi. Cảnh báo telemetry không ngăn test thực thi.
- Không SSH, push, deploy hay sửa production env. Chưa thử PayOS thật hoặc
  một phiên Runtime thật; test dùng callback/chứng cứ và Postgres local.

## Anh cần kiểm / quyết khi rollout

1. Push hai commit local và chạy CI trong môi trường chuẩn.
2. Tạm dừng checkout/grant worker trong rollout; migration kích hoạt catalog
   mới nên không để customer binary cũ bán gói mới trong khoảng chuyển tiếp.
3. Cấp quyền bốn bảng projection theo runbook, triển khai usage trước customer
   và admin, rồi mở lại checkout. Không rollback usage về binary không hiểu hạn
   sau khi đã bán gói có hạn.
4. Smoke PayOS webhook lặp + một phiên live qua mốc hết hạn trên staging.
5. Chọn khoảng 12 tài khoản nhận trial; không có quota tự động hoặc Free checkout.
6. Catalog subscription cũ vẫn còn trong API cho tương thích; Web public mới chỉ
   bán phút. Nếu muốn đóng cả checkout subscription cũ, đó là quyết định bổ sung
   ngoài yêu cầu vô hiệu hóa topup cũ.

## File thay đổi

- `cmd/customer-service/internal/domain/contracts.go`
- `cmd/customer-service/internal/domain/models.go`
- `cmd/customer-service/internal/payment/usage_client.go`
- `cmd/customer-service/internal/repository/credit_packs_postgres_test.go`
- `cmd/customer-service/internal/repository/postgres.go`
- `cmd/customer-service/internal/repository/postgres_settlement_test.go`
- `cmd/customer-service/internal/usecase/credit_packs_test.go`
- `cmd/customer-service/internal/usecase/customer.go`
- `cmd/customer-service/internal/usecase/settlement.go`
- `cmd/platform-admin-service/credit_commands.go`
- `cmd/platform-admin-service/credit_packs_postgres_test.go`
- `cmd/usage-service/internal/delivery/http/live_credit_handler.go`
- `cmd/usage-service/internal/domain/credit_windows.go`
- `cmd/usage-service/internal/domain/credit_windows_test.go`
- `cmd/usage-service/internal/domain/live_credit.go`
- `cmd/usage-service/internal/repository/credit_lots.go`
- `cmd/usage-service/internal/repository/postgres_live_credit_repository.go`
- `cmd/usage-service/internal/usecase/credit_packs_postgres_test.go`
- `cmd/usage-service/internal/usecase/live_credit.go`
- `cmd/usage-service/internal/usecase/live_credit_fixture_test.go`
- `cmd/usage-service/internal/usecase/live_credit_lease.go`
- `cmd/usage-service/internal/usecase/live_credit_settlement.go`
- `cmd/usage-service/main_test.go`
- `docs/contracts/credit-packs-v1.md`
- `docs/reviews/pricing-packs-20261025.md`
- `docs/runbooks/live-credit-ledger.md`
- `migrations/000089_credit_packs_v1.down.sql`
- `migrations/000089_credit_packs_v1.up.sql`
