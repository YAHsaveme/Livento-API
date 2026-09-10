# Kiến trúc Livento sau phân tách

## Sở hữu và luồng dữ liệu

```mermaid
flowchart LR
  User[Người dùng] --> Web[Livento-Web: Studio / Site]
  Web --> Gateway[Livento-API: Gateway]
  Gateway --> Auth[Auth / Tenant]
  Gateway --> Business[Stream / Host / Customer / Platform]
  Gateway --> Connector[AI Connector]
  Gateway --> Reports[Usage / Analytics / Moderation / Audit]
  Business --> DB[(PostgreSQL / Object storage)]
  Business --> Bus[Kafka / Redis / Realtime]
  Connector --> AI[AI Backend độc lập]
  AI --> Engines[LLM / TTS / Avatar providers]
  AI --> Media[Media / LiveKit]
  Web -->|Token phiên do backend cấp| Media
```

| Hệ thống | Sở hữu | Không sở hữu |
|---|---|---|
| Livento-Web | UI, route, tương tác, SCSS/assets, DTO giao diện, PWA | Credential AI, phân quyền authoritative, database/migration |
| Livento-API | Tài khoản/tenant, dữ liệu thương mại, audit/budget, event routing, gateway và hạ tầng tích hợp | Model weights, training/inference của AI, component React |
| AI Runtime | Entity/script toàn cục, generation, LLM/TTS/avatar, pipeline media của AI | JWT/role workspace Livento và frontend Livento |

Không có quy tắc thư mục duy nhất áp dụng cho mọi doanh nghiệp lớn. Lựa chọn ở đây dựa trên ranh giới runtime, trách nhiệm nghiệp vụ, dependency đang có và khả năng build độc lập. Giữ mô hình service hiện hữu; không sinh thêm service hoặc tầng trừu tượng chỉ để đổi cây thư mục.

## Backend

`go.work` chứa 13 executable service và một module `pkg`. Mỗi service có `main.go` làm composition root; các package `internal` ngăn import xuyên biên giới service. Delivery chuyển HTTP/event vào usecase, usecase áp dụng quyền và nghiệp vụ rồi gọi repository/provider. Một số service nhỏ không cần đủ mọi tầng.

Các file Go lớn được tách thành những nhóm khai báo cùng package, giữ visibility, transaction và behavior. `go-decomposition.json` ghi lại nguồn chuyển đổi. Test đọc source được chuyển sang đọc toàn bộ nhóm khai báo production, loại `_test.go` để không tự thỏa bằng chuỗi assertion của test.

`runtimeops` là adapter mới trong AI connector, gồm catalog, authorization/execution và forwarding. Snapshot backend được embed khi build, nên AI thêm endpoint không tự làm tăng bề mặt quyền của Livento đang triển khai. Auth JWT của Livento chạy trước allowlist operator; role workspace không thay thế allowlist.

## Frontend

`apps/studio` giữ ứng dụng đầy đủ. `apps/site` là Next shell chuyển đổi từng phần, không xóa vì trùng một số trang và cũng không thay Vite trước khi có đầy đủ nghiệp vụ Studio. `packages/contracts` là package TypeScript dùng chung giữa hai app; mỗi app có lockfile riêng để không ép đổi toolchain trong lần tách.

HTTP transport chung quản lý session, envelope và lỗi. Mười hai client feature giữ route theo tenant, payload và media upload hiện có. `api.ts` là facade tương thích để không buộc toàn bộ component đổi cùng lúc. Feature mới dùng thư mục riêng có component, client, schema helpers và SCSS.

SCSS entrypoints giữ thứ tự cascade từ CSS cũ, dùng partial nhỏ và `@use`. Các URL asset được điều chỉnh khi partial xuống thư mục con. Không chuyển build output/dependency CSS sang source SCSS. BEM và `min-width` áp dụng ở module mới; responsive rule cũ được giữ khi chuyển đổi để tránh thay đổi hiển thị ngoài mục tiêu.

## Hợp đồng và bảo mật dữ liệu

Bốn OpenAPI AI đã được snapshot, hash và lập danh mục 60 operation. Trong đó 44 operation public backend có biểu mẫu và lệnh qua Livento operator catalog. Các endpoint provider còn lại thuộc triển khai nội bộ của AI hoặc facade TTS/LiveAvatar hiện có; không công khai provider credential trong browser. Danh mục endpoint không phải bằng chứng inference thực tế.

Các entity/script set của AI không có tenant isolation tương ứng với Livento. Bởi vậy các thao tác toàn cục dùng quyền platform operator. Luồng tenant giữ facade hiện hữu với tenant/session/resource mapping. Chuyển dữ liệu toàn cục thành dữ liệu khách hàng riêng cần thiết kế mapping/ownership có kiểm chứng; không mở generic proxy cho mọi owner để tạo cảm giác tích hợp đầy đủ.

Canonical Livento OpenAPI chứa đầy đủ path/schema vận hành, được đồng bộ từ spec riêng bằng `sync-runtime-operations-contract.py`; `--check` phát hiện bản bundle lệch mà không ghi file. Script `verify-ai-contracts.py` kiểm tra hash, JSON references, operation IDs và bản embed, có thể đối chiếu AI source chỉ đọc. Kiểm thử gateway kiểm tra method/path/token và actor; UI kiểm tra nhập liệu, JSON/audio/SSE và thao tác hủy chờ.

## Triển khai, vận hành và vòng đời

Backend Docker/CI thuộc API; Vite/Next Docker/CI thuộc Web. API Compose có `LIVENTO_WEB_ROOT` cho build context sibling. Gateway, observability và Terraform toàn hệ thống do API điều phối; image frontend vẫn được phát hành riêng. CI của từng repository build được khi checkout riêng; chỉ chạy full local stack cần cấu hình địa chỉ và image của hệ thống còn lại.

Các môi trường bắt đầu bằng env example, không tự chép secret hoặc state Terraform từ checkout cũ. Tách repository không tương đương triển khai. Trước khi cutover: xác minh images, migrations, session cookie/CORS, gateway, AI compatibility và canary media. Giữ artifact rollback cho cả frontend/backend tương thích và theo dõi metric/audit sau khi chuyển.

## Phạm vi bảo toàn và phát triển tiếp

Checkout Livento ban đầu có thay đổi chưa commit; nguồn được kiểm kê bằng SHA-256 và đưa vào bản tách. Bản gốc được giữ như điểm khôi phục, không bị coi là file thừa. Chỉ các prototype đã xác minh không có build/route hoặc proxy TTS trùng luồng Go/AI mới bị loại trong bản tách; manifest cleanup giải thích từng file.

55 thao tác Studio đã chuyển từ App sang 10 module có context rõ kiểu, cùng một module helper; App giữ state, subscription và composition. Đối chiếu cây cú pháp xác nhận 64 hàm action/helper giữ nguyên body và tham số. Test hành vi bổ sung bảo vệ retry idempotency, chặn phát thiếu điểm đến, dọn egress lỗi và giới hạn sửa cast. Các runbook production xác định điều kiện kiểm chứng với AI/GPU/provider thật; unit test không thay thế bằng chứng vận hành.
