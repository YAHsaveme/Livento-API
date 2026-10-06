# Danh mục service và quy tắc mở rộng

Đây là bản đồ trách nhiệm của các module có `go.mod` trong workspace. Tên dưới đây đang được Compose, CI, image và cấu hình triển khai sử dụng. Đội sở hữu sản phẩm/SLO cần được tổ chức phân công; CODEOWNERS hiện chỉ là người phụ trách fallback đã có trong repository.

| Module | Trách nhiệm chính |
|---|---|
| `cmd/auth-service` | Danh tính, đăng nhập và vòng đời phiên/token |
| `cmd/tenant-service` | Workspace/tenant, thành viên và phạm vi truy cập |
| `cmd/ai-host-service` | Hồ sơ KOL/host và cấu hình được Livento quản lý |
| `cmd/stream-service` | Dự án/phiên phát, cast, media, lifecycle và egress/recording |
| `cmd/ai-connector-service` | Facade tới AI, ánh xạ ngữ cảnh và công cụ operator có phân quyền |
| `cmd/ai-publisher-agent` | Tiến trình cầu nối xuất bản media AI |
| `cmd/platform-connector-service` | OAuth/webhook/sự kiện và tích hợp nền tảng bán hàng |
| `cmd/realtime-gateway` | Kết nối và phân phối sự kiện realtime |
| `cmd/customer-service` | Gói dịch vụ, yêu cầu tư vấn, hội thoại hỗ trợ, đơn thanh toán và subscription |
| `cmd/usage-service` | Usage, ngân sách và xử lý sự kiện chi phí |
| `cmd/analytics-service` | Thu thập và truy vấn phân tích nghiệp vụ/lưu lượng |
| `cmd/moderation-service` | Kiểm duyệt và điều kiện chuyển sự kiện sang AI |
| `cmd/audit-service` | Ghi nhận dấu vết sự kiện phục vụ kiểm tra |
| `cmd/platform-admin-service` | Dashboard nội bộ chỉ đọc xuyên tenant; danh tính operator, read role và audit role riêng; mặc định tắt |
| `pkg` | Hạ tầng Go dùng chung: config, middleware, database, eventbus, metrics, storage và hợp đồng |

`main.go` ghép dependency; package `internal` giữ implementation thuộc service. Một số tiến trình nhỏ đang đặt các file cùng package `main`, phù hợp phạm vi của chúng; không ép thêm package tầng rỗng. Module dùng chung không được phụ thuộc vào `cmd/*`.

Khi thêm service: chứng minh ranh giới dữ liệu/nghiệp vụ và nhu cầu chạy độc lập; khai báo `go.mod`/`go.sum`, `go.work`, `Makefile`, matrix CI/CD và cấu hình triển khai liên quan. Cập nhật OpenAPI/events, hướng dẫn vận hành và catalog này. `verify-repository-structure.py` kiểm tra workspace/Makefile/đăng ký service trong CI cùng cặp migration; code review vẫn phải xem đầy đủ matrix và hạ tầng.

Tests nằm cạnh package Go sử dụng. Không tạo thư mục `tests/` rỗng ở root chỉ để giống một mẫu dự án khác. `docs/openapi/upstream` và bản embed của AI connector trùng nội dung có chủ đích; hash gate bảo đảm tương thích.

Liên quan: [ranh giới ba hệ thống](repository-boundaries.md), [hợp đồng AI](ai-operation-inventory.md), [Studio và media xuyên hệ thống](professional-live-studio.md), [runbooks](../README.md).

Quyết định bố trí dựa trên [hướng dẫn tổ chức module Go](https://go.dev/doc/modules/layout) và các runtime hiện có, không áp dụng một cây thư mục duy nhất cho mọi quy mô doanh nghiệp.
