# Vận hành YouTube Live Comments

Ngày cập nhật: 2026-08-24

## Phạm vi

Platform connector dùng YouTube Data API chính thức để tìm broadcast đang active,
lấy `liveChatId`, đọc comment theo cursor và đưa message vào durable canonical
inbox. Dispatcher phát event raw sang moderation; chỉ message được duyệt mới đi
tới AI connector.

Không dùng OCR, screen scraping, cookie trình duyệt hoặc private API. OBS/TikTok
Studio chỉ phát hình; collector comment chạy độc lập ở backend.

## Điều kiện bật

1. Schema đã ở version 29.
2. `COMMENT_DISPATCHER_ENABLED=true` và Kafka/database/Redis healthy.
3. `PLATFORM_TOKEN_ENCRYPTION_KEY` là AES key production trong secret manager.
4. Google OAuth client có callback chính xác và scope
   `https://www.googleapis.com/auth/youtube.force-ssl`.
5. Tài khoản YouTube đã kết nối lại để Livento nhận offline refresh token.
6. Đặt `YOUTUBE_COMMENT_COLLECTOR_ENABLED=true` rồi rollout platform connector.

Service fail-fast nếu bật collector nhưng thiếu dispatcher, khóa mã hóa token hoặc
Google OAuth credentials. Không đưa các secret này vào biến `VITE_*`.

## Cách bind phiên

- Khuyến nghị: đặt `stream_sessions.external_session_id` bằng YouTube broadcast ID.
- Nếu để trống, collector chỉ bind tự động khi channel có đúng một broadcast active.
- Không có broadcast: state `backoff`, thử lại theo discovery interval.
- Nhiều broadcast: state `backoff` với `ambiguous_active_broadcast`; operator phải
  chọn đúng broadcast cho phiên, collector không tự đoán.

Sau lần bind đầu, grace window mặc định 10 giây loại lịch sử cũ. Cursor và
`pollingIntervalMillis` được lưu trong `platform_live_comment_bindings`, nên pod
khác có thể tiếp tục sau restart hoặc reschedule.

## Trạng thái vận hành

| State | Ý nghĩa | Xử lý |
| --- | --- | --- |
| `discovering` | Chưa có live chat | Kiểm tra broadcast ID và trạng thái live |
| `active` | Đọc comment bình thường | Theo dõi last success/cursor |
| `backoff` | Provider/quota/network tạm lỗi | Chờ bounded retry; không restart loop thủ công |
| `auth_required` | Token hết quyền hoặc refresh thất bại | Kết nối lại YouTube trong Studio |
| `ended` | Live chat kết thúc/tắt | Tạo phiên mới nếu cần |

Readiness của service đo vòng sweep database và vòng đời worker. Lỗi quota/auth
của một tenant không làm toàn bộ pod mất ready; binding lỗi được cô lập bằng state.

## Kiểm thử trước production

1. Dùng channel test và broadcast private/unlisted.
2. Xác minh comment mới xuất hiện đúng một lần sau moderation.
3. Restart pod giữa phiên; xác minh cursor resume và không mất comment mới.
4. Thu hồi OAuth; xác minh `auth_required`, không lộ token trong log.
5. Gây 429/5xx qua test double; xác minh Retry-After/backoff có giới hạn.
6. Kết thúc live; xác minh binding chuyển `ended`.
7. Gửi comment prompt-injection/PII; xác minh moderation chặn trước AI/TTS.

## Giới hạn hiện tại

- Transport hiện dùng REST `liveChatMessages.list`. Google khuyến nghị
  `streamList` cho low latency; đó là nâng cấp kế tiếp, không phải điều kiện để
  dùng luồng REST chính thức.
- Delivery inbox-to-Kafka là at-least-once. Event ID cố định cho phép downstream
  deduplicate khi crash sau Kafka ACK nhưng trước cập nhật `published`.
- Cần credential thật để chạy E2E với Google; unit/race/contract test không thay
  thế rehearsal private/unlisted.

## Tài liệu chính thức

- [liveBroadcasts.list](https://developers.google.com/youtube/v3/live/docs/liveBroadcasts/list)
- [liveChatMessages.list](https://developers.google.com/youtube/v3/live/docs/liveChatMessages/list)
- [liveChatMessages.streamList](https://developers.google.com/youtube/v3/live/docs/liveChatMessages/streamList)
- [OAuth 2.0 cho ứng dụng web server](https://developers.google.com/identity/protocols/oauth2/web-server)
