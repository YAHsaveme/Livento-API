# Avatar riêng của khách (BYOK avatar)

Khách (workspace) có thể dùng tài khoản nhà cung cấp avatar của CHÍNH HỌ (LemonSlice, Simli, bitHuman) để chi phí avatar do họ chịu.
Hai avatar mặc định của Livento vẫn dùng tài khoản LemonSlice của nền tảng, không đổi.
Hợp đồng gốc: `BYOK_AVATAR_CONTRACT_2026-11-01.md` (023-prep); hợp đồng JSON cho Web: `BYOK_AVATAR_API_CONTRACT_2026-11-01.md`.

## Chỉ dành cho gói trả phí (không cần cờ, không migration)

Chỉ workspace đang có gói trả phí mới dùng được avatar riêng. Định nghĩa "trả phí" (cùng kiểu điều kiện với `min_plan_code` của avatar catalog):
`customer_subscriptions.status = 'active'`, `current_period_end` rỗng hoặc còn hạn, và gói (`service_plans`) có `product_kind = 'plan'` và `amount_vnd > 0`.
Gói `free` (0 đ), gói hết hạn/`past_due`/`cancelled`/`expired`, và workspace chỉ mua thêm phút (top-up/credit pack, không đổi subscription) đều là KHÔNG trả phí.
Không biết (không có bộ kiểm tra, lỗi truy vấn) = không trả phí (fail closed).

- Chặn bằng `402 AVATAR_PLAN_REQUIRED`: thêm khóa, kiểm tra khóa, tạo/sửa avatar riêng, và bắt đầu phiên (`Verify` trước khi trừ ngân sách, `SealForSession` ngay trước khi niêm khóa). Workspace hết hạn không bắt đầu được phiên BYOK.
- Vẫn cho phép: liệt kê, xóa kết nối, gỡ (retire) avatar, để workspace hết hạn tự xóa khóa.
- Lỗi truy vấn gói: `503 AVATAR_PROVIDER_UNAVAILABLE` ở các thao tác ghi (vẫn chặn), `byok_allowed=false` ở danh sách.
- `GET /avatar-connections` trả thêm `byok_allowed` (bool) để Web ẩn/khóa panel.
- Không cần grant mới: service ai-connector đọc `customer_subscriptions`/`service_plans` bằng role sở hữu như `ListVisibleAvatarCatalog`.

## Cờ và biến môi trường (mặc định TẮT)

| Biến | Dịch vụ | Ý nghĩa |
|---|---|---|
| `LIVENTO_BYOK_AVATAR_ENABLED` | ai-connector-service (S1) | Bật tính năng. Tắt: không đọc khóa, không dựng mã hóa, các route trả 404 `BYOK_AVATAR_DISABLED`, avatar riêng không hiện trong picker và không khởi động được. |
| `AVATAR_CRED_MASTER_KEY` | S1 | base64 của đúng 32 byte. Mã hóa khóa nhà cung cấp khi lưu (AES-256-GCM). Chỉ S1. |
| `AVATAR_CRED_MASTER_KEY_ID` | S1 | Mã khóa, mặc định `k1` (lưu cạnh bản mã để xoay khóa). |
| `AVATAR_CRED_MASTER_KEY_PREV` / `_PREV_ID` | S1 | Tùy chọn: khóa cũ chỉ để GIẢI MÃ khi xoay khóa (id khác khóa chính). |
| `AVATAR_CRED_TRANSIT_KEY` | S1 và S2 (Runtime) | base64 32 byte, khác hẳn master key. Niêm phong khóa khi gửi S1 -> S2. |
| `AVATAR_CRED_TRANSIT_KEY_ID` | S1 và S2 | mặc định `t1`. |
| `AI_RUNTIME_INTERNAL_TOKEN` | S1 | Bắt buộc khi bật (đã dùng cho avatar catalog). |
| `LIVENTO_BYOK_PROVIDERS` | S1 | Danh sách nhà cung cấp được bật, mặc định `lemonslice`. Ví dụ `lemonslice,simli`. `bithuman` chỉ bật khi ghi rõ (chưa kiểm chứng). |

Bật cờ mà thiếu khóa, khóa sai độ dài, trùng master/transit, thiếu `AI_RUNTIME_INTERNAL_TOKEN` hoặc tên nhà cung cấp lạ: dịch vụ TỪ CHỐI KHỞI ĐỘNG và log ra tên biến thiếu (không bao giờ in giá trị khóa).
Sinh khóa: `openssl rand -base64 32`. Đặt trong file env của dịch vụ, không đưa vào git, không dán vào chat.
Thứ tự bật: (1) migration 000098; (2) Runtime có `AVATAR_BYOK_ENABLED=true` + cùng `AVATAR_CRED_TRANSIT_KEY`; (3) API; (4) Web `VITE_BYOK_AVATAR_ENABLED=true`.

## Dữ liệu và bảo mật

- Bảng `tenant_avatar_connections` (RLS theo `app.current_tenant`): khóa chỉ lưu dạng bản mã `nonce||ciphertext||tag`, AAD = `tenant_id|connection_id|provider`. Chỉ một câu lệnh (`GetAvatarConnectionSecret`) đọc cột bí mật; list/get không bao giờ chọn nó.
- Tối đa 5 kết nối còn sống mỗi workspace (trigger trong DB, an toàn khi tạo song song).
- Xóa kết nối = xóa mềm và XÓA SẠCH bản mã (ràng buộc CHECK trong DB). Avatar dùng kết nối đó chuyển `hidden` (không xóa); phiên đang chạy không bị ảnh hưởng.
- `avatar_catalog` có thêm `connection_id` và `provider` (suy ra từ `kind`). Khóa ngoại ghép `(connection_id, owner_tenant_id, provider)` buộc avatar chỉ dùng kết nối cùng workspace, cùng nhà cung cấp. Avatar nền tảng không đổi (`connection_id` NULL).
- Khi bắt đầu phiên: API kiểm tra kết nối còn sống TRƯỚC khi trừ ngân sách/gọi nhà cung cấp; lỗi `AVATAR_CONNECTION_UNAVAILABLE` (409). Sau đó giải mã và niêm phong thành envelope AES-256-GCM (AAD `session_id|tenant_id|provider|exp`, hiệu lực 120 giây) và chỉ gửi envelope sang Runtime (HTTP thường, không bao giờ gửi khóa dạng rõ). Runtime giải mã trong bộ nhớ cho phiên đó.
- Nhật ký: tạo/kiểm tra/xóa kết nối và tạo/sửa/ngừng avatar riêng ghi vào `tenant_audit_events` (không có bí mật). Rate limit: tạo 10 lần/giờ/workspace, kiểm tra 10 lần/giờ/workspace, ghi avatar 30 lần/giờ/workspace (trong bộ nhớ một tiến trình; ai-connector chạy một bản; NẾU chạy nhiều instance thì bộ giới hạn này phải chuyển sang Redis, nếu không mỗi instance đếm riêng). `secret_hint` là 4 ký tự cuối chỉ khi khóa dài từ 16 ký tự, khóa ngắn hơn thì hint rỗng.
- Không có bí mật trong log, response, lỗi: lỗi từ Runtime khi có khóa khách bị lược chỉ còn mã `AVATAR_*`.

## Xoay master key

1. Đặt `AVATAR_CRED_MASTER_KEY_PREV` = khóa hiện tại và `AVATAR_CRED_MASTER_KEY_PREV_ID` = ĐÚNG id đang lưu trong cột `secret_key_id` của các dòng cũ (kiểm bằng truy vấn ở bước 2; mặc định `k1`, nếu đặt sai thì kết nối cũ không giải mã được). Đặt khóa mới với id MỚI khác id cũ (ví dụ `k2`), khởi động lại. Kết nối cũ vẫn đọc được; kết nối mới dùng `k2`.
2. Hiện chưa có lệnh mã hóa lại hàng loạt: các kết nối cũ vẫn dùng `k1` đến khi khách thêm lại. Chỉ bỏ khóa PREV khi không còn dòng nào có `secret_key_id` cũ:
   `SELECT secret_key_id, count(*) FROM tenant_avatar_connections WHERE deleted_at IS NULL GROUP BY 1;`

## Xóa dữ liệu workspace

`scripts/ops/erase-tenant.sql` xóa `tenant_avatar_connections` (có cột `tenant_id`) và avatar riêng của workspace (`avatar_catalog.owner_tenant_id`), theo đúng thứ tự khóa ngoại. Kiểm chứng bằng `scripts/test-m8-erasure-postgres.sh` và `scripts/test-byok-avatar-postgres.sh`.

## Kiểm thử (cổng S4)

`bash scripts/test-byok-avatar-postgres.sh` (cần Docker, Go, openssl). Chạy Postgres tạm thời, áp mọi migration, kiểm: RLS với role không phải owner NOBYPASSRLS, tối đa 5 kết nối khi tạo song song, xóa mềm xóa bản mã, avatar chỉ tham chiếu kết nối cùng tenant/provider, catalog nền tảng không đổi, nhật ký không lộ bí mật, xóa workspace, migration 000098 down/up. Cùng script chạy luôn test thuần (mã hóa + vector Go/Python, service, bắt đầu phiên, handler HTTP, từ chối khởi động). Cục bộ không có cgo: `LIVENTO_GO_RACE=off`.
Vector kiểm tra chung Go/Python: `cmd/ai-connector-service/internal/avatarcred/testdata/transit_vector.json`.

## Chưa kiểm chứng

- Chưa chạy với Runtime thật, chưa có tài khoản Simli/bitHuman trả phí để thử.
- Đường dẫn trợ giúp (`help_url`) của nhà cung cấp là trang chủ, chưa kiểm tra liên kết sâu.
- Mẫu mã avatar bitHuman (`[A-Za-z0-9_-]{3,64}`) là suy đoán.

## Trước khi deploy

- Role của ai-connector phải là chủ (owner) các bảng mới, vì `avatar_catalog` không có policy cho role thường: `SELECT relname, pg_get_userbyid(relowner) FROM pg_class WHERE relname IN ('tenant_avatar_connections','avatar_catalog','tenant_audit_events');` phải ra đúng role mà ai-connector đăng nhập. Nếu không phải owner thì cấp quyền cần thiết (SELECT/INSERT/UPDATE trên `tenant_avatar_connections`, INSERT trên `tenant_audit_events`, và quyền ghi `avatar_catalog` kèm policy) trước khi bật cờ.

## Đợt 2: Beyond Presence, Tavus, Anam, Runway (migration 000099, TẤT CẢ CHƯA KIỂM CHỨNG)

Cùng cơ chế BYOK, cùng envelope, khóa theo phiên. `LIVENTO_BYOK_PROVIDERS` nhận thêm `beyondpresence`, `tavus`, `anam`, `runway` (gọi tên rõ mới bật; mặc định chỉ `lemonslice`). Provider không có trong danh sách vẫn được liệt kê nhưng `available=false` (Web ẩn). Ví dụ giá trị: `lemonslice` (mặc định), `lemonslice,simli`, `lemonslice,simli,tavus`.

Điều kiện BẬT từng provider (cả hai phía, mới được đưa cho khách):

| Provider | Cờ API (`LIVENTO_BYOK_PROVIDERS`) | Cờ Runtime S2 | Trạng thái |
|---|---|---|---|
| lemonslice | mặc định bật | (backend sẵn có) | đã chạy thật (khóa nền tảng) |
| simli | `simli` | Runtime #138 đã deploy | CHƯA thử với khóa khách thật |
| bithuman | `bithuman` | `BITHUMAN_ENABLED` | UNVERIFIED, chưa có tài khoản |
| beyondpresence | `beyondpresence` | `BEYOND_PRESENCE_ENABLED` | UNVERIFIED |
| tavus | `tavus` | `TAVUS_ENABLED` | UNVERIFIED |
| anam | `anam` | `ANAM_ENABLED` | UNVERIFIED |
| runway | `runway` | `RUNWAY_ENABLED` | UNVERIFIED |

Tất cả provider đợt 2 PHẢI giữ TẮT ở cả hai phía cho tới khi có một spike thật (khóa thật, một phiên thử: vào phòng LiveKit, nhận audio PCM, ra video, interrupt, kết thúc, kiểm mã lỗi 401/402/429). Các giả định về URL, header, rate lấy mẫu và mã lỗi nằm trong docstring `byok_providers.py` của Runtime PR #140. Mẫu mã avatar của bốn hãng này là suy đoán từ tài liệu công khai.

`avatar_catalog.avatar_params` (JSONB, mặc định `{}`): tối đa 4 khóa, giá trị chuỗi khớp `[A-Za-z0-9_.-]{1,64}`; DB chỉ ép HÌNH DẠNG, danh sách khóa cho phép theo provider do Go kiểm (tavus `pal_id` tuỳ chọn, anam `avatar_model` tuỳ chọn, runway `kind` bắt buộc `avatar|preset`). Chỉ hàng avatar riêng (có `connection_id`) mới mang params. Params được gửi sang Runtime cạnh `avatar_agent_id`, KHÔNG nằm trong envelope bí mật (không phải bí mật). Avatar đã được host config/phiên tham chiếu thì không đổi được `provider_ref`, `kind` và `avatar_params` (trigger AV001, API trả 409 `AVATAR_IN_USE`).
Kind mới: `beyondpresence_avatar`, `tavus_face`, `anam_avatar`, `runway_avatar` (provider suy ra từ kind). Migration 000099 dựng lại cột `provider` (cột sinh ra không đổi biểu thức tại chỗ); giá trị cũ giữ nguyên. Down 000099 xóa avatar/kết nối của bốn hãng mới (chỉ dùng cho dev).

## Rollback

Trên production rollback bằng rollback stamp của gói deploy (đặt lại cờ TẮT và bản code trước). KHÔNG chạy `000098_byok_avatar_connections.down.sql`: file đó chỉ dành cho môi trường dev, nó xóa avatar riêng và toàn bộ kết nối. Migration 000098 chỉ thêm, bản code cũ vẫn chạy được trên schema mới.