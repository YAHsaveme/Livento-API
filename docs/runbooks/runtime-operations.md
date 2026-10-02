# Vận hành AI qua Livento

## Phạm vi và quyền

AI backend hiện lưu entity và script set dùng chung. Vì vậy `/van-hanh-ai` là công cụ platform operator. Không cấp quyền này qua role owner/admin của workspace. Luồng khách hàng dùng facade `/api/v1/workspaces/{tenantID}/...` với kiểm tra tenant hiện có.

1. Có tài khoản Livento thật; lấy user ID từ dữ liệu quản trị được phép truy cập.
2. Thêm đúng user ID vào `AI_RUNTIME_OPERATOR_USER_IDS` ở service `ai-connector-service`. Dùng danh sách ngăn cách bằng dấu phẩy; rỗng sẽ tắt quyền vận hành.
3. Cấu hình `AI_RUNTIME_BASE_URL`, viewer token và admin token khớp hệ thống AI. Khi `APP_ENV=production`, origin vận hành yêu cầu HTTPS. Không đưa token vào Vite, Next public env hoặc file commit.
4. Khởi động lại service Livento để nạp allowlist. Trên Terraform dùng `ai_runtime_operator_user_ids`; Compose và ConfigMap có biến tương ứng.
5. Đăng nhập bằng tài khoản được chỉ định và mở `/van-hanh-ai`. Route nằm ở Studio/Vite. Site Next chưa thay thế màn hình này.

## Công việc

| Nhóm | Thao tác | Quyền phía AI |
|---|---|---|
| Dữ liệu sản phẩm | Danh sách, chi tiết, lưu, xóa, gợi ý, xem trước | Viewer token của backend |
| Kịch bản | Tạo bộ, bản nháp, kiểm tra, tạo/sửa/tạo lại, duyệt, batch, theo dõi và hủy batch | Viewer token; actor được Livento gán |
| Nhân vật | Danh sách, tạo/sửa/xóa, tái tạo idle | Viewer token |
| Phiên | Chỉ tạo phiên. Attach, config, events, plan, say, interrupt, script-set, stop và phòng media LiveKit đã bị loại khỏi danh mục (P0-FB-015); dùng facade tenant | Viewer token; phạm vi toàn cục chỉ dành operator |
| Xem và nghe | Không còn trong danh mục: cấp thông tin xem LiveKit (`/media/livekit/room/{session_id}`) đã bị loại (P0-FB-015); dùng facade tenant `media/token` | Viewer token |
| Cấu hình AI | Health/config đã che secret, engine LLM/TTS, preset, nghe thử | Admin token |

Biểu mẫu tạo từ snapshot hợp đồng đã review. Các object/array có thể nhập JSON; chế độ nội dung nâng cao hỗ trợ đầy đủ nested schema và các giá trị rỗng/null. Backend AI xác thực nghiệp vụ và phiên bản. Lỗi 409/422 không được biến thành thành công. Khi duyệt, trường `actor` do frontend gửi không được tin cậy; Livento thay bằng user ID trong JWT.

Đối với tài nguyên thuộc workspace, ưu tiên luồng Studio để giữ mapping, audit và budget hiện hữu. Không tạo session toàn cục qua công cụ vận hành rồi giả định session đã được đăng ký vào workspace Livento.

## Luồng HTTP và giới hạn

Browser đọc `GET /api/v1/operations/ai-runtime/capabilities` và gửi `POST /execute` với `operation_id`, path/query parameters và body. Backend chỉ cho phép operation đã được embed; không nhận URL đích tùy ý. Path ID giới hạn chữ/số/`_`/`-`, tối đa 256 ký tự. Dữ liệu lớn hơn hoặc ID khác chuẩn phải được đánh giá qua hợp đồng trước khi mở rộng.

Backend dùng credential của server, không chuyển cookie hoặc bearer token Livento sang AI. Redirect upstream bị từ chối. Request tối đa 2 MiB; response thông thường tối đa 32 MiB; SSE tối đa 8 MiB và 5 phút. Gateway tắt buffering cho tuyến SSE. Client giữ tối đa 32.000 ký tự tiến độ và cho phép dừng chờ. Việc dừng chờ không khẳng định tác vụ AI đã bị hủy; dùng thao tác hủy batch nếu cần.

Lệnh mutate không tự retry ở màn hình vận hành. Idempotency key được chuyển cho AI, nhưng bảo đảm idempotency tùy operation upstream. Khi kết nối mất sau mutation, đọc lại tài nguyên trước khi thử lại.

Log vận hành ghi actor ID, operation ID và HTTP status; không ghi script, body hay credential. Response chỉ giữ loại nội dung cần dùng, không chuyển Set-Cookie của AI và luôn `private, no-store`.

## Chẩn đoán

| Kết quả | Cần kiểm tra |
|---|---|
| 401 | Phiên Livento hoặc credential server bị AI từ chối |
| 403 | User ID thực tế có trong allowlist; không dùng tenant ID thay user ID |
| 400 | Operation ID, body JSON, path/query và giới hạn kích thước |
| 404/409/422 | Resource ID, revision, payload và trạng thái nghiệp vụ phía AI |
| 502 | Origin, DNS/TLS, AI health, redirect/định dạng response/kích thước |
| 503 | Allowlist, viewer/admin token, origin production HTTPS |
| 501 từ AI | AI đang tắt engine manager/provider tương ứng; không thể tạo năng lực đó chỉ ở frontend |

## Kiểm chứng và cập nhật hợp đồng

Chạy `python scripts/verify-ai-contracts.py --ai-root ../ai-livestream-commerce-vn` để so snapshot với source. Script chỉ đọc. Khi upstream thay đổi, phải review operation, tenant model, credential và UI input trước khi cập nhật bốn snapshot cùng provenance và bản embed. Không tự nâng hợp đồng AI khi triển khai Livento.

`tools/runtimeops-preview` là fixture loopback dùng handler Livento thật và HTTP upstream giả. Nó không kiểm chứng model, GPU, speech quality, database AI hoặc SFU. Nghiệm thu thật dùng các runbook compatibility/production E2E hiện có và kênh được phép phát thử. Repo AI giữ nguyên trong toàn bộ quy trình này.
