# Sự cố Studio / ngân sách ngày 11-10-2026

## Bằng chứng và phạm vi

- S1 auth-service: `/refresh` 401 lúc `14:04:49.299429171Z`, 200 lúc `14:04:49.302986491Z`. Web chưa single-flight; Redis xoá JTI khi rotate. Web sửa trong PR riêng cùng đợt này.
- Không bật grace token ở API trong đợt này. Chấp nhận lại token đã revoke một cách đơn giản sẽ làm yếu logout/disable-account và có thể tạo nhiều successor. Nếu cần chống race giữa tab/replica: Redis atomic rotation trả **cùng successor** trong tối đa 10 giây, phân biệt revoke chủ động, ràng buộc user/session, kiểm tra account và quyền mới nhất, không lưu token thô. Cần thiết kế/test riêng cho crash và revoke-family. Single-flight Web giải quyết race đã chứng minh trong một trang; nhiều tab vẫn là giới hạn.
- Start runtime nhận downgrade bị từ chối trước khi gọi provider nhưng thiếu Release. Test tái hiện trên mã cũ: hai trường hợp downgrade/lock đều có `releases=0`; bản sửa Release ngay khi **đã xác nhận** budget denial. Release dùng context không bị huỷ bởi request; HTTP client vẫn có timeout. Nếu Evaluate timeout/mất phản hồi, giữ reservation tới TTL vì lần retry có thể nhận cached allow; xoá nó sẽ cho phép start không giữ chỗ. Hỏng usage-service khi Release vẫn được log và còn TTL làm fallback, không tuyên bố bảo đảm tức thì trong outage.
- Không thay bảng `budget_policies`, không bật flag và không chạy live test.

## Vì sao 432 USD/giờ

`budget_estimator.go` và env S1 thực tế giống nhau: base 500 micro-USD, audio 20.000 micro-USD/giây, video 100.000 micro-USD/giây. Tổng `0,0005 + 3600 × (0,02 + 0,10) = 432,0005 USD`. Không phải hoá đơn nhà cung cấp. Thời lượng được nhân số KOL/provider, mặc định 3600 giây nếu không có lịch kết thúc; chuẩn bị và idle cũng có thể phát sinh chi phí thật.

Giá tham khảo công khai, kiểm tra 11-10-2026 (chưa xác nhận tier/hoá đơn của tài khoản Anh):

| Thành phần | Cách tính / giới hạn |
| --- | --- |
| LemonSlice | [Trang giá](https://lemonslice.com/pricing) hiện hiển thị Starter 0,22 USD/phút vượt gói, tối đa 30 phút/call. Ví dụ bảo thủ 13,20 USD/giờ/KOL; idle có tính tiền, từ khi yêu cầu call đến khi terminate. Đây **không** phải đơn giá Professional đã xác nhận. |
| LiveKit | [Trang giá](https://livekit.com/pricing): Ship WebRTC 0,0005 USD/participant/phút, downstream 0,12 USD/GB, RoomComposite video 0,02 USD/phút sau phần bao gồm. Ví dụ 3 participant + 1 egress + 2 GB/giờ: 1,53 USD. Người xem Facebook không đồng nghĩa participant LiveKit; tính thêm recorder/rollover overlap nếu có. Runtime ở S2 tự host nên không cộng agent deployment cloud tự động. |
| Gemini | [Gemini 3.8 Flash](https://ai.google.dev/gemini-api/docs/pricing): đến 31-12-2026, 0,75 USD/triệu input và 3,75 USD/triệu output (cả thinking). Ví dụ 1 triệu input + 100.000 output/giờ = 1,125 USD; là giả định tải, cần đo token thực. |
| TTS | Bộ nhớ bàn giao ghi GPU VieNeu 0,092 USD/giờ. Chưa kiểm tra hợp đồng/hoá đơn hiện tại; còn tính idle máy, không nên dùng giá TTS cloud thay thế. |

Ví dụ tổng trên ~15,95 USD/giờ, chưa gồm subscription cố định, S1/S2, chuẩn bị, rollover overlap, nhiều KOL và lưu trữ. Đề xuất **ước tính thí điểm ~30 USD/provider-hour**, giữ monthly limit 1.000 USD, 80%/100%; kiểm tra hoá đơn/usage sau live được Anh cho phép trước khi chốt. Không đủ bằng chứng gọi 30 USD là chi phí thật hay upper bound cho mọi cấu hình.

## Cấu hình đề xuất, chưa áp dụng

Thêm `BUDGET_ESTIMATE_RUNTIME_SECOND_MICROS` riêng cho continuous runtime; 0 (mặc định) giữ nguyên hành vi 432,0005 USD/giờ. Giá generation/live-chat không đổi. Nếu Anh chọn 8334: một giờ/provider reserve `30,0029 USD`, hai provider-hours `60,0053 USD`. Đây là reserve governance, độc lập Live Credit.

Anh có thể quyết định đặt dòng sau trong `/opt/livento/deploy/.env.023`, rồi recreate **ai-connector-service** với base compose mới và restart nginx:

```dotenv
BUDGET_ESTIMATE_RUNTIME_SECOND_MICROS=8334
```

Không tắt ngân sách, không tăng monthly limit để che đơn giá sai. Nếu sau khi đo nhu cầu Anh chủ động chọn tăng 1.000 → 2.000 USD, SQL tham khảo (không đã chạy):

```sql
BEGIN;
SET LOCAL lock_timeout = '3s';
UPDATE budget_policies
SET monthly_limit_usd = 2000.000000, version = version + 1
WHERE tenant_id = '2734ae9b-656b-4f77-85cc-9839124fc161'
  AND monthly_limit_usd = 1000.000000
  AND downgrade_threshold_bps = 8000 AND lock_threshold_bps = 10000
RETURNING tenant_id, monthly_limit_usd, version;
COMMIT;
```

Không sửa các reservation production bằng SQL trong đợt này.

Giới hạn đã có trước bản vá: legacy runtime retry sau provider/media failure có thể nhận cached allow của request budget đã released. P0 failed generation bị cấm retry và cần phiên mới. Cần sửa hợp đồng reacquire/attempt identity riêng trước khi dùng legacy retry như cơ chế đảm bảo budget; không mở rộng Release sang unknown Evaluate outcome.

## Downgrade

Giữ fail-closed: Runtime hiện không có điều khiển bỏ video/giảm resolution an toàn. Không coi downgrade là đã áp dụng hoặc cho chạy vượt lock. Hướng tiếp theo: policy hỗ trợ workload không downgrade được, giữ reserve toàn phần và chỉ cảnh báo ở soft threshold khi còn dưới hard lock; cần hợp đồng policy/audit rõ ràng. Bản vá hiện tại loại bỏ reservation bị rò, còn start từ chối đúng chính sách hiện hành. Cấu hình giá hợp lý giúp tránh chạm 80% chỉ sau hai phiên.

## Kiểm chứng sau deploy (Anh cho phép live riêng)

- Hai request Web cần refresh đồng thời chỉ tạo một `/refresh`; expired login giữ phiên Studio và returnTo.
- Mở/F5 phiên ready có preparation và binding đúng generation phải khôi phục bước, script, không gọi create/generate mới.
- Start bị budget từ chối: provider chưa start, reservation request ID `ai-runtime-session:<mapping-id>` được released ngay khi usage-service khả dụng.
- Giữ exact-head CI S4 và independent review trước merge. Không có migration trong bản vá.
