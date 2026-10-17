# Xử lý yêu cầu xóa dữ liệu (M8)

Trang công khai hứa: yêu cầu xóa được xác nhận và **hoàn tất trong tối đa 30 ngày**, xóa hoặc ẩn danh tài khoản, sản phẩm,
kịch bản, kết nối Page và token, dữ liệu phiên; bản sao lưu còn thêm một thời gian ngắn; phần luật bắt buộc giữ thì được
thông báo. Tài liệu này là quy trình để giữ đúng lời hứa đó. Hai script SQL đã được chứng minh trên dữ liệu giả
(`scripts/test-m8-erasure-postgres.sh`), nhưng **chưa từng chạy trên dữ liệu thật**: lần đầu cần Anh chạy cùng.

## 0. Tiếp nhận (ngày 0)
1. Yêu cầu đến email hỗ trợ. Chỉ xử lý khi thư đến **từ chính địa chỉ email đăng nhập của tài khoản**, hoặc người gửi trả lời
   được một thư xác nhận gửi về địa chỉ đó (chống người lạ xin xóa hộ).
2. Ghi vào sổ yêu cầu (bảng tính hoặc ticket): ngày nhận, email, loại (A merchant / B người xem), hạn = ngày nhận + 30.
3. Trả lời xác nhận đã nhận (mẫu ở mục 6). Không hứa nhanh hơn 30 ngày.

## 1. Loại A: xóa cả tài khoản/tenant của một merchant
Điều kiện: không có phiên nào của tenant đang `preparing/ready/live/paused/ending` (script từ chối). Kết thúc phiên trước.

1. Tìm tenant: `SELECT t.id, t.name FROM tenants t JOIN tenant_members m ON m.tenant_id = t.id JOIN users u ON u.id = m.user_id WHERE u.email = '<email>';`
   Nếu người dùng có nhiều tenant, hỏi lại họ muốn xóa tenant nào hay tất cả.
2. **Xem trước** những gì sẽ mất: `SELECT count(*) FROM stream_sessions WHERE tenant_id = '<id>';` (và sản phẩm, kịch bản). Hỏi lại merchant
   một lần nếu còn credit chưa dùng (credit không hoàn lại khi xóa).
3. Chạy script bằng đăng nhập **chủ cơ sở dữ liệu** (cùng cách `deploy-s1.sh` lấy DSN chủ từ container, không in ra):
   ```
   psql -X -v ON_ERROR_STOP=1 -v tenant=<uuid> -v operator='<tên người chạy>' -v confirm=ERASE -f scripts/ops/erase-tenant.sql
   ```
   Script chạy trong **một giao dịch**: lỗi gì cũng quay lại như cũ. In ra số dòng xóa theo từng bảng và **mã xác nhận**. Ghi mã vào sổ.
4. Việc script **không** làm được (làm tay, ghi vào sổ):
   - Facebook: nhắn merchant gỡ Livento trong Cài đặt Facebook → Ứng dụng và trang web (token Page đã bị xóa khỏi Livento, nên
     Livento không còn đọc/phát được, nhưng quyền cấp trên Facebook vẫn còn cho tới khi họ gỡ).
   - Nhà cung cấp: xóa agent avatar (LemonSlice), mẫu giọng (TTS) và các phòng LiveKit còn sót của tenant, nếu có.
   - Tệp đa phương tiện đã tải lên (ảnh sản phẩm, mẫu giọng): kiểm tra kho lưu trữ và xóa theo tiền tố tenant. **Anh xác nhận kho này nằm ở đâu**
     (chưa có trong tài liệu này).
   - Redis: refresh token tự hết hạn; tài khoản đã bị vô hiệu nên không cấp được token mới.
   - **ClickHouse (số liệu phân tích):** giữ sự kiện theo tenant (kể cả mã băm người xem) tới hết thời hạn lưu mặc định 730 ngày, **lâu hơn lời hứa 30 ngày**, nên phải xóa riêng:
     `CLICKHOUSE_CLIENT='clickhouse-client ...' bash scripts/ops/erase-tenant-clickhouse.sh <tenant> <database>` (mặc định chỉ IN câu lệnh; đọc rồi thêm `--execute`).
     Script này **chưa chạy thử với ClickHouse thật** (chỗ viết không có): lần đầu phải chạy khô, đọc, rồi chạy có người giám sát; theo dõi `system.mutations` tới khi xong.
     Nếu production không có ClickHouse thì bỏ qua và ghi vào sổ.
5. Kiểm tra: `SELECT action, created_at FROM tenant_audit_events WHERE tenant_id = '<id>' AND action = 'tenant.erase';` phải có đúng một dòng.

## 2. Loại B: người xem muốn xóa bình luận/hồ sơ của họ trong một tenant
Cần mã định danh Facebook của người xem (author id trong bình luận) và tenant. Người xem thường chỉ gửi tên và đường dẫn bình luận;
tìm `author_id` trong `platform_comment_inbox` theo nội dung/thời điểm, **xác nhận với người gửi** rồi mới chạy:
```
psql -X -v ON_ERROR_STOP=1 -v tenant=<uuid> -v viewer=<author id> -v operator='<tên>' -v confirm=ERASE -f scripts/ops/erase-viewer.sql
```
Xóa hồ sơ, tín hiệu, tin nhắn chat, bình luận bị cách ly; **ẩn** (giữ dòng, bỏ nội dung và mã người dùng) bình luận trong hộp thư bình luận
và hàng đợi kiểm duyệt, và mọi yêu cầu/phản hồi AI có nhắc mã đó. Audit chỉ ghi 12 ký tự băm của mã, không ghi mã gốc.
Người xem cùng bình luận ở nhiều tenant: chạy cho từng tenant. Mã người xem được so khớp **nguyên văn** (không hiểu `%`/`_` như ký tự đại diện).
ClickHouse chỉ lưu **mã băm** người xem: `sha256(<ANALYTICS_VIEWER_HASH_SALT>:<tenant>:<viewer id>)` (muối nằm trong env của analytics-service, mặc định là `JWT_SECRET`);
xóa theo băm này: `ALTER TABLE <db>.engagement_events DELETE WHERE tenant_id = '<tenant>' AND viewer_id_hash = '<băm>'` (cũng chưa chạy thử với ClickHouse thật).

## 3. Phần được giữ lại và lý do
Giữ nguyên (không có dữ liệu cá nhân trực tiếp, chỉ mã, số tiền/mili giây, thời gian): đơn thanh toán và gói đăng ký, sổ Live Credit, bảng chi phí
và ngân sách, lệnh cấp credit của admin, nhật ký audit của tenant. Đây là chứng từ giao dịch và nhật ký toàn vẹn. **Thời hạn giữ theo quy định kế toán
hiện hành: Anh xác nhận với kế toán** rồi ghi vào Chính sách quyền riêng tư (hiện chỉ nói "phần pháp luật yêu cầu phải giữ lại").
**Điều cần biết:** một người dùng thuộc cả tenant A và B, khi A bị xóa, vẫn là tài khoản đang dùng (vì còn B); các chứng từ giữ lại của A (đơn thanh toán, audit) còn trỏ tới mã tài khoản đó.
Muốn người đó bị xóa hoàn toàn thì phải xóa **mọi** tenant của họ; khi đó tài khoản mới được ẩn danh và các chứng từ không còn trỏ được tới ai. Đây là lựa chọn có chủ đích (chứng từ giao dịch phải giữ), cần Anh xác nhận với kế toán/pháp lý.
Bảng hỗ trợ không có `tenant_id` (hội thoại hỗ trợ và tin nhắn, yêu cầu liên hệ) được xóa theo mã tài khoản **và theo email** của tài khoản bị xóa.
Dòng tenant được ẩn danh (tên "Đã xóa", slug `deleted-…`, cấu hình rỗng); tài khoản chỉ thuộc tenant này bị đổi email thành `deleted-<id>@deleted.invalid`,
xóa tên/mật khẩu/Google id và vô hiệu hóa. Tài khoản còn thuộc tenant khác **không bị đụng**.

## 4. Bản sao lưu
Bản sao lưu hằng đêm (S3, giữ 14 ngày; sao ngoài sang S4, giữ 30 ngày) còn chứa dữ liệu đã xóa cho tới khi luân chuyển hết:
**tối đa 30 ngày** sau ngày xóa. Nói điều này trong thư xác nhận. Quy tắc khi phải khôi phục từ backup: **sau khi khôi phục, chạy lại**
`erase-tenant.sql` cho mọi tenant đã có sự kiện `tenant.erase` (`SELECT DISTINCT tenant_id FROM tenant_audit_events WHERE action = 'tenant.erase';`,
chỉ cần với tenant chưa có tên "Đã xóa" trong bản khôi phục) và `erase-viewer.sql` theo sổ yêu cầu loại B.

## 5. Facebook gọi lại yêu cầu xóa (Data Deletion Request Callback)
**Chưa có, và PR này không làm** (tách thành M8b, cần Anh đồng ý). Nghĩa là hiện **chưa nhận được yêu cầu xóa tự động từ phía Meta**: chỉ xử lý qua email. Ô "Data deletion instructions URL" trong console Meta đã từng từ chối mọi URL. Theo tài liệu Meta (kiểm ngày 17/10/2026): endpoint **HTTPS** nhận
`POST` có `signed_request` (xác minh HMAC-SHA256 bằng App Secret, đọc `user_id` là mã theo ứng dụng), phải **bắt đầu xóa** dữ liệu của người đó và trả JSON
`{ "url": "<trang trạng thái>", "confirmation_code": "<mã>" }`; trang trạng thái phải cho người dùng đọc được tiến độ; Meta nhắc định kỳ (~21 ngày) danh sách
mã cần xóa. Đây là việc code nhỏ ở API (bảng yêu cầu + endpoint + trang trạng thái), **cần Anh đồng ý trước khi làm** (xem hồ sơ Meta, mục việc còn lại).
Lưu ý: mã người dùng Meta gửi là mã theo ứng dụng của người **đăng nhập Facebook**; mã người bình luận trên Page là mã khác, nên loại B vẫn xử lý bằng email.

## 6. Mẫu thư
**Xác nhận đã nhận (ngày 0):** "Livento đã nhận yêu cầu xóa dữ liệu của <email> ngày <ngày>. Chúng tôi sẽ hoàn tất trong tối đa 30 ngày và gửi thư xác nhận khi xong."

**Hoàn tất:** "Livento đã xóa hoặc ẩn danh dữ liệu của <tenant/tài khoản> ngày <ngày>, mã xác nhận <mã>. Còn giữ lại theo quy định: chứng từ giao dịch và sổ credit
(không chứa thông tin cá nhân trực tiếp). Bản sao lưu sẽ hết dữ liệu này chậm nhất ngày <ngày + 30>. Vui lòng gỡ Livento khỏi Facebook (Cài đặt → Ứng dụng và
trang web) nếu chưa làm."

## 7. Chứng minh
`scripts/test-m8-erasure-postgres.sh` (CI trên S4): từ chối khi thiếu xác nhận, tenant không tồn tại, phiên đang chạy; xóa người xem rồi tenant; không còn dòng nào
ở bảng không giữ, không còn token; sổ credit và audit còn; tenant B và người dùng chung không đổi; chạy lần hai bị từ chối. Danh sách bảng lấy từ catalog,
nên bảng thêm sau này tự được xóa; bảng mới là **sổ giao dịch bất biến** thì phải thêm vào danh sách giữ lại trong cả `erase-tenant.sql` và `erasure-assert.sql`,
nếu không script sẽ báo lỗi và quay lại (không xóa nhầm).
