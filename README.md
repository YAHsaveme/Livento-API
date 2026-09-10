# Livento API

Backend của Livento: tài khoản, workspace, KOL, phiên livestream, media, kênh bán hàng, điều phối AI, kiểm duyệt, ngân sách, analytics và audit. Repository này sở hữu dữ liệu nghiệp vụ, phân quyền và điều phối; mô hình, inference và pipeline AI thuộc repository AI độc lập.

## Cấu trúc liên kết

```text
LIVENTO/
├── Livento-API/                 # Repository hiện tại
├── Livento-Web/                 # Studio, Site, SCSS và hợp đồng TypeScript
├── ai-livestream-commerce-vn/    # AI độc lập; không sửa trong lần phân tách
└── Livento/                    # Checkout gốc giữ để đối chiếu/khôi phục
```

```text
Livento-API/
├── cmd/<service>/              # Mỗi service là một Go module
│   ├── main.go                 # Khởi tạo, wiring, lifecycle
│   ├── internal/domain/        # Mô hình và quy tắc nghiệp vụ
│   ├── internal/usecase/       # Ca sử dụng và điều phối
│   ├── internal/repository/    # PostgreSQL và adapter bên ngoài
│   ├── internal/delivery/      # HTTP và consumer sự kiện
│   └── migrations/            # Migration riêng của service nếu có
├── pkg/                        # Module dùng chung: auth, audit, storage, HTTP…
├── migrations/                 # Migration PostgreSQL nền tảng
├── deployments/                # Gateway, local, preview, K8s, observability
├── infrastructure/             # Terraform bootstrap, modules, production
├── docs/                       # Kiến trúc, OpenAPI, ADR, runbook, kiểm chứng
├── scripts/                    # Kiểm tra và vận hành backend
├── Dockerfile                  # Build bằng SERVICE_NAME
├── docker-compose.yaml
└── go.work                     # Danh sách module là nguồn chính thức
```

## Khởi động local

Yêu cầu Go theo `go.work` (1.26.7 tại thời điểm tách), Docker Compose v2, Python 3 cho kiểm tra hợp đồng. Windows dùng PowerShell; các target Makefile yêu cầu shell POSIX. Không sao chép credential AI vào frontend.

```powershell
Copy-Item .env.example .env
# Điền giá trị local vào .env; không commit file này.
docker compose --env-file .env config --quiet
docker compose --env-file .env up -d postgres redis kafka clickhouse minio createbuckets livekit
docker compose --env-file .env --profile app up -d --build
```

Kiểm tra `http://localhost:8080/healthz`. Mỗi service có `/healthz`; cổng mặc định 8001–8012. Publisher chạy cùng stack. Chạy Vite từ `../Livento-Web` hoặc thêm profile `frontend` để build frontend trong Compose. `LIVENTO_WEB_ROOT` mặc định là `../Livento-Web`, tính từ thư mục chứa Compose. Đổi biến này nếu đặt hai repository ở vị trí khác.

Migration phải áp dụng đúng thứ tự và chỉ vào database đã chọn. Xem các runbook hiện có trong `docs/runbooks/`, các migration service và `Makefile`; không dùng `down -v` đối với dữ liệu cần giữ.

## Kết nối AI

Đọc [kiến trúc ba hệ thống](docs/architecture/repository-boundaries.md), [danh mục 60 endpoint](docs/architecture/ai-operation-inventory.md), [ma trận tích hợp hiện hữu](docs/architecture/ai-runtime-capability-matrix.md) và [runbook vận hành AI](docs/runbooks/runtime-operations.md).

- `AI_RUNTIME_BASE_URL`: địa chỉ backend AI truy cập được từ Livento-API. Trong container, `localhost` là chính container; dùng hostname mạng hoặc `host.docker.internal` cho host phát triển.
- `AI_RUNTIME_VIEWER_TOKEN` và `AI_RUNTIME_ADMIN_TOKEN`: credential server tương ứng với cấu hình AI có sẵn. Giữ trong secret store hoặc môi trường backend.
- `AI_RUNTIME_OPERATOR_USER_IDS`: các user ID Livento được quản lý tài nguyên AI toàn cục, ngăn cách bằng dấu phẩy. Mặc định rỗng: đóng chức năng vận hành. Owner workspace không tự có quyền này.
- Các biến TTS, LiveAvatar, LiveKit, webhook, media, budget tiếp tục nằm trong `.env.example` và runbook hiện hữu. Cấu hình theo chức năng sử dụng, không bật demo fallback ở production.
- Production yêu cầu HTTPS cho origin AI của màn hình vận hành. Engine nội bộ không mở trực tiếp cho browser.

API vận hành nằm ở `/api/v1/operations/ai-runtime/capabilities` và `/execute`. Giao diện tại `/van-hanh-ai` trong Studio. Facade theo workspace hiện có vẫn phục vụ luồng khách hàng. JSON, âm thanh và SSE được chuyển qua backend, có giới hạn và hủy chờ từ client.

## Kiểm thử

```powershell
python scripts/verify-ai-contracts.py
python scripts/verify-ai-contracts.py --ai-root ../ai-livestream-commerce-vn
./scripts/Test-Repository.ps1
docker compose --env-file .env.example --profile app --profile frontend config --quiet
```

`Test-Repository.ps1` kiểm tra format, test, vet và build tất cả module trong workspace. CI còn kiểm tra race, module manifests, vulnerabilities, Docker, K8s, Terraform, secret scanning và các kế hoạch canary. Xem báo cáo kiểm chứng (bằng chứng nội bộ, lưu riêng) để phân biệt bước đã chạy và điều kiện còn thiếu.

Kiểm thử giao diện có fixture riêng: `go run ./cmd/ai-connector-service/tools/runtimeops-preview`, sau đó chạy `npm run dev:operations-preview` trong `../Livento-Web/apps/studio`. Chỉ lắng nghe loopback; không liên hệ AI thật. Không dùng công cụ này làm service triển khai.

## Quy ước phát triển

Tên package Go viết thường; tên file `snake_case.go` theo trách nhiệm. Một service không import `internal` của service khác. `pkg` chỉ chứa năng lực thật sự dùng chung. Giữ transaction, tenant checks và idempotency ở backend; không thay bằng kiểm tra giao diện. Chia file theo ca sử dụng/adapter, không chỉ theo số dòng. Không tạo thêm lớp inference khi AI đã sở hữu chức năng đó.

Thêm endpoint phải cập nhật handler, OpenAPI, quyền, route gateway, client và kiểm thử hành vi. Cập nhật hợp đồng AI là một thay đổi cần review: đối chiếu source, cập nhật snapshot/provenance/catalog và chạy lại các gate. Script kiểm tra không tự sửa AI.

## Triển khai và khôi phục

Dockerfile nhận `SERVICE_NAME`, tạo binary tối giản và chạy user không đặc quyền. Frontend có Dockerfile và CI riêng trong Livento-Web. Gateway và hạ tầng tích hợp thuộc API. Các hướng dẫn preview/AWS/Kubernetes hiện có được giữ trong `docs/` và `deployments/`.

Không có deployment hoặc Git push nào được thực hiện chỉ bằng việc phân tách thư mục. Trước khi chuyển production, chạy canary thật với tenant và kênh thử được phép; kiểm tra comment → AI → media → egress. Khôi phục bằng artifact frontend/backend tương thích đã lưu; checkout Livento gốc vẫn là bản đối chiếu cho lần chuyển đổi, bao gồm thay đổi chưa commit của người dùng.

Xem [nghiên cứu và quyết định](docs/architecture/research-decisions.md). Kế hoạch, manifest và bằng chứng nghiệm thu chi tiết được lưu trong hồ sơ nội bộ theo quyền truy cập.

## Hướng dẫn làm việc và tình trạng cấu trúc

[Chỉ mục tài liệu](docs/README.md) · [Đóng góp](CONTRIBUTING.md) · [Bảo mật](SECURITY.md).

Kiểm tra riêng cấu trúc bằng `python scripts/verify-repository-structure.py`; gate PowerShell đã bao gồm bước này. Binary sinh khi kiểm chứng nằm trong `build/verification/`.
