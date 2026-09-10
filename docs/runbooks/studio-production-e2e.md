# LIVENTO Studio Production E2E Gate

Ngày cập nhật: 2026-09-05

Đây là cổng kiểm chứng bắt buộc cho Studio 2–4 KOL trước khi bật production.
Probe chỉ gọi API Livento; frontend và công cụ vận hành không gọi trực tiếp AI
Runtime. JWT, LiveKit token, provider token, RTMP URL và stream key không được
in ra terminal hoặc ghi vào báo cáo.

## Bằng chứng mà probe thu thập

Một lần chạy đạt phải chứng minh toàn bộ các điều kiện sau:

1. gateway HTTPS và AI Runtime readiness hoạt động;
2. tạo được một draft riêng với ordered cast 2–4 KOL và tenant binding đúng;
3. AI connector tạo provider session thật cho toàn bộ cast;
4. media endpoint trả đúng một capability ngắn hạn cho mỗi KOL;
5. probe join từng LiveKit room độc lập và nhận ít nhất một video RTP packet;
6. managed Studio Egress chuyển sang `EGRESS_ACTIVE`;
7. nếu truyền destination ID, đủ backend-managed RTMP output được tạo;
8. lệnh `/say` trực tiếp được AI Runtime chấp nhận;
9. một catalog kỹ thuật không thương mại và run plan giới hạn được gắn vào
   chính draft kiểm thử, không sao chép catalog hoặc tuyên bố của khách hàng;
10. probe mở SSE theo đúng workspace/session trước khi gửi chính xác một event
    `viewer.comment` chuẩn;
11. cổng comment-to-speech chỉ đạt khi Director phát
    `ai.runtime.coordinator.speak_finished` với `state=completed` và action
    `answer_fact` hoặc `answer_cluster`; `speak_failed`, `terminal_failure`, SSE
    lỗi hoặc hết thời gian đều làm lần chạy thất bại;
12. bản ghi MP4 được reconcile về trạng thái `ready` trong Studio library;
13. egress, provider runtime và stream session được dừng hoặc đóng bằng
    compensation kể cả khi một bước giữa chừng thất bại.

Kết quả recording-only không chứng minh RTMP. Release đa nền tảng phải chạy với
ít nhất một destination sandbox hoặc production đã được owner phê duyệt.
HTTP readiness 200 và việc `/say` chỉ được chấp nhận cũng chưa chứng minh Director
có thể trả lời bình luận. Không được bỏ qua bước comment-to-speech ở mục 11.

## Chuẩn bị cast

Tạo một file ngoài Git, ví dụ `D:\LiventoSecure\e2e-cast.json`:

```json
[
  {
    "ai_host_id": "host-id-1",
    "ai_host_config_id": "approved-config-id-1"
  },
  {
    "ai_host_id": "host-id-2",
    "ai_host_config_id": "approved-config-id-2"
  }
]
```

Thứ tự trong file là thứ tự sân khấu. Member đầu tiên là primary; các member còn
lại là cohost. Mỗi host/config phải thuộc đúng workspace và đã có runtime avatar
mapping hợp lệ.

## Chạy plan không thay đổi production

Plan không cần JWT. Khi có `-Execute`, wrapper hỏi access token owner/admin bằng
prompt ẩn. Không truyền JWT trên command line và không lưu JWT vào file cast.

```powershell
.\scripts\production\Invoke-LiventoStudioE2E.ps1 `
  -TenantID "workspace-id" `
  -CastFile "D:\LiventoSecure\e2e-cast.json"
```

Lệnh trên chỉ xác minh input và in kế hoạch; không gọi API.

## Chạy sandbox provider với recording

```powershell
.\scripts\production\Invoke-LiventoStudioE2E.ps1 `
  -TenantID "workspace-id" `
  -CastFile "D:\LiventoSecure\e2e-cast.json" `
  -SpeechTimeout ([timespan]::FromSeconds(60)) `
  -Execute
```

`SpeechTimeout` chỉ giới hạn thời gian chờ câu trả lời hoàn tất; tăng giá trị này
khi provider sandbox có cold start chậm. Không dùng giá trị lớn để che một
`speak_failed` hoặc `terminal_failure`.

## Chạy production provider và RTMP

Destination phải được tạo trước trong Destination Vault. Script chỉ nhận ID,
không nhận RTMP URL hay stream key.

```powershell
.\scripts\production\Invoke-LiventoStudioE2E.ps1 `
  -TenantID "workspace-id" `
  -CastFile "D:\LiventoSecure\e2e-cast.json" `
  -DestinationID "destination-id-tiktok","destination-id-youtube" `
  -ProductionProvider `
  -Execute
```

Chạy một lần với 2 KOL và một lần với 4 KOL trước release. Dùng destination
sandbox/review khi nền tảng chưa cấp quyền production. Egress và provider có thể
phát sinh chi phí trong khoảng `HoldDuration`. Catalog canary không tạo sản phẩm,
giá, khuyến mãi hoặc đơn hàng thương mại trong dữ liệu khách hàng.

## Cleanup và xử lý sự cố

Mặc định probe tự cleanup. Không dùng `-KeepResources` trong CI. Nếu tiến trình bị
kill trước khi compensation hoàn tất:

1. mở Studio bằng đúng workspace;
2. dừng mọi egress còn active của project có tiền tố
   `LIVENTO production E2E`;
3. stop AI Runtime của session đó;
4. cancel phiên `draft/preparing/ready`, hoặc stop rồi complete phiên `live`;
5. xác minh không còn egress active và không còn provider session đang tính phí.

Nếu comment-to-speech hết thời gian hoặc thất bại trong khi `/health/ready` vẫn
trả 200, coi release là bị chặn. Kiểm tra event
`ai.runtime.coordinator.speak_failed` hoặc
`ai.runtime.coordinator.terminal_failure` trong luồng vận hành theo correlation
ID; không in token hoặc nội dung secret vào ticket.

Không xóa recording trước khi nhóm phát hành đã lưu bằng chứng trạng thái, kích
thước và khả năng tải lại từ Studio library.
