# Kiến trúc Professional Live Studio

Studio là mặt điều hành tuần tự của Livento. Người mới chỉ thấy quyết định cần
làm ở bước hiện tại; các chi tiết runtime, storage, egress, credential, retry và
đồng bộ được tự động hóa ở backend.

## Hành trình người dùng

1. **Mở dự án**: chọn “Dự án mới” hoặc mở/nhân bản một phiên đã lưu. Mở dự án cũ
   đi thẳng vào nội dung với KOL và media đã lưu; phiên đã kết thúc luôn được
   nhân bản thành draft để không sửa lịch sử phát.
2. **KOL AI cho phiên mới**: chọn 1–4 KOL trước khi tạo project. Với dự án đang
   chỉnh sửa, người dùng có thể quay lại bước này để thay toàn bộ đội hình khi
   lifecycle còn cho phép. Cast chuẩn được lưu theo phiên; Livento tạo một
   provider session thật cho từng member và hợp nhất tối đa bốn LiveKit track.
3. **Nội dung**: đổi tên, script, background, project video, audio, loop, volume,
   start offset và giọng KOL trong một editor đơn giản; runtime/catalog chỉ được
   chuẩn bị sau khi project đã lưu thành công. Giọng mặc định không cần cấu hình;
   preset hoặc WAV clone nằm sau một disclosure và lựa chọn được lưu theo dự án.
4. **Kênh phát**: chỉ hydrate destination ID đã lưu cho đúng phiên. Mặc định
   không chọn kênh và không tự chọn lại sau khi người dùng bỏ chọn.
5. **Kiểm tra**: xác nhận nội dung, runtime, catalog và destination.
6. **Lên sóng**: double-confirm 6 giây; backend khởi tạo room/runtime, start và
   xác minh egress output, sau đó mới chuyển phiên sang live.
7. **Điều hành**: xem KOL thật qua LiveKit, chat/realtime, ngắt lời, lời dẫn,
   recording, stop/emergency và trạng thái egress thật.

Toolbar “Dự án” luôn cho phép quay lại thư viện. Editor dùng toàn bộ chiều cao
khả dụng: media library bên trái, preview đúng tỷ lệ 9:16, 16:9 hoặc 1:1 và
timeline ở giữa, inspector bên phải; tablet/mobile chuyển thành một cột theo thứ
tự preview → media → inspector.

## Project và media model

- `stream_sessions`: project/lifecycle/title/script metadata.
- `stream_session_cast`: đội hình chuẩn, đúng một primary.
- `generation_artifacts`: media reusable hoặc recording.
- `stream_session_assets`: attachment/timeline với role, sort order và playback.

Upload là hai bước: xin presigned PUT, upload thẳng S3/MinIO, rồi complete để
backend kiểm tra size/MIME bằng HEAD. Browser dùng public S3 endpoint; service và
Egress dùng internal endpoint. File lỗi không được đánh dấu ready.

Duplicate project chạy trong transaction, copy cast và attachment đang active,
giữ nội dung chỉnh sửa nhưng xóa destination, external/runtime/egress/live state.
Idempotency key ngăn click/retry tạo nhiều bản sao.

## Output composition thật

Khi phiên có background/video/overlay/audio hoặc có nhiều hơn một KOL,
`stream-service` không dùng layout speaker mặc định. Nó tạo URL
`studio-layout.html` chứa đường dẫn manifest được
mã hóa và xác thực bằng AES-GCM. Token manifest hết hạn sau 15 phút; URL media
riêng có hạn 48 giờ để phiên 24/7 không mất asset giữa chừng. LiveKit Egress tự
thêm `url`, `token`, `layout`; renderer:

- tải manifest `no-store` cùng origin;
- kết nối primary room bằng token do Egress cấp và từng cohost room bằng token
  media ngắn hạn do ai-connector mint;
- phát background/project video/audio theo playback config;
- với mỗi nhóm background, project video và audio nền, attachment mới nhất là
  bản đang hoạt động; các bản trước vẫn còn trong timeline để chọn lại nhưng
  không bị phát chồng;
- gắn remote participant video/audio track;
- chỉ phát tín hiệu `START_RECORDING` sau khi đủ số video track thật của cast,
  font và media frame đầu sẵn sàng;
- phát `END_RECORDING` khi teardown.

Manifest chỉ có title, cast tối thiểu, attachment role/type/order/playback, URL
media ký tạm và token LiveKit cohost ngắn hạn. Nó không có tenant ID, storage
key, AI config ID, actor, provider session ID hay credential dài hạn; route luôn
`private, no-store` và gateway che path capability khỏi access log.
Client không được đặt `custom_base_url`; nếu phiên có composition nhưng renderer,
secret hoặc internal signer thiếu, start egress trả 503 thay vì âm thầm phát sai.

## Recording và tái sử dụng 24/7

Nút “Ghi hình” tạo RoomComposite Egress MP4 bằng storage credential phía server.
Backend bỏ qua filepath do client gửi, tạo key theo tenant/session/artifact, đăng
ký artifact pending và dừng egress nếu đăng ký thất bại. List/stop egress vẫn
hoạt động khi business session đã terminal để có đường recovery, rồi reconcile
file hoàn tất thành artifact ready có duration/size; video xuất hiện trong thư
viện và có thể gắn lại, loop hoặc dùng cho phiên 24/7.

Production không cấp IAM user hoặc access key dài hạn cho Egress. Livento tạo
role cross-account chỉ cho phép principal LiveKit đã review gọi `sts:AssumeRole`
kèm external ID; session của role chỉ được `PutObject`/multipart vào
`recordings/*` và dùng KMS qua S3. Stream service gửi role ARN/external ID trong
request managed recording nhưng không trả chúng về browser hoặc log. Local
MinIO vẫn dùng static credential tách biệt. Thiếu bất kỳ thành phần production
nào làm service fail lúc khởi động và Terraform chặn `deploy_services=true`.

Broadcast egress và recording egress được phân biệt bằng output thật. UI không
coi OAuth “đã kết nối” là đang phát; `isBroadcasting` chỉ đúng khi session có
active stream output.

## Trust boundary và RBAC

- Browser không nhận AI admin/viewer token, OAuth token, stream key, LiveKit
  server secret, S3 credential hoặc provider runtime ID.
- Owner/admin mới được create/update/delete project assets, cast, runtime và
  egress. Member/viewer chỉ đọc trạng thái đã che secret.
- Stop/update egress xác minh egress ID thuộc room của đúng stream session.
- Destination được mã hóa tenant-bound; stream service resolve qua internal
  secret ngay trước khi start/update.
- Direct RTMP URL và custom Egress page bị tắt trong production.
- Backend cưỡng chế quyền; disabled UI chỉ là UX.

## Realtime và lỗi fail-closed

Studio dùng authenticated fetch-stream SSE, `Last-Event-ID`, replay giới hạn,
dedupe, exponential reconnect, abort khi đổi phiên và tối đa 250 event UI.

- AI/runtime chưa ready: không lên sóng.
- Media upload chưa ready: không attach/output.
- Destination không active hoặc không thuộc tenant: không resolve.
- Egress start/verify lỗi: không chuyển live; cho retry rõ ràng.
- Layout composition thiếu cấu hình: 503, không fallback sang hình sai.
- Đổi stream: reset state theo session và chỉ tính bước khi snapshot đúng
  `stream_session_id` đã tải xong.

## Cấu hình production

- `STUDIO_EGRESS_LAYOUT_URL`
- `STUDIO_LAYOUT_SIGNING_SECRET` tối thiểu 32 ký tự
- `AI_RUNTIME_MEDIA_SECRET` và `AI_CONNECTOR_INTERNAL_SECRET` là cùng một secret
  nội bộ mạnh, tách khỏi operator secret
- `AI_CONNECTOR_INTERNAL_URL` chỉ trỏ tới ai-connector trong private network
- `S3_ENDPOINT` nội bộ và `S3_PUBLIC_ENDPOINT` cho browser
- LiveKit/Egress, destination vault, AI Runtime và object storage hoạt động
- `LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED=false`
- `LIVEKIT_RECORDING_REQUIRED=true`
- `LIVEKIT_RECORDING_ASSUME_ROLE_ARN` và
  `LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID` do Terraform quản lý
- migration đến version 27
- unit/contract/build/browser QA và rehearsal private/unlisted đạt

Xem thêm [ma trận AI Runtime](./ai-runtime-capability-matrix.md).
