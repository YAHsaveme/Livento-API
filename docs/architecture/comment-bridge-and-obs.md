# Comment Bridge đa nền tảng và OBS/TikTok Studio

Ngày: 2026-08-26

## Mục tiêu

Tách hai trách nhiệm độc lập:

- encoder/media plane phát hình qua Livento Direct, OBS Studio hoặc TikTok Studio;
- comment bridge nhận tương tác bằng API chính thức, chuẩn hóa, kiểm duyệt rồi mới
  cho KOL AI phản hồi.

OBS WebSocket không phải nguồn bình luận. Không screen-scrape DOM, OCR cửa sổ chat
hoặc dùng private API làm đường production mặc định.

## Luồng bắt buộc

```text
Provider collector/webhook
  -> verified durable inbox
  -> livestream.chat.message.received
  -> moderation-service
      -> allow: livestream.chat.message.approved -> ai-connector-service
      -> review/escalate/block: moderation queue, không gọi AI
  -> AI tạo câu trả lời
  -> grounding/output moderation
  -> TTS/avatar
  -> LiveKit/OBS/TikTok Studio output
```

Input gate và durable canonical comment inbox cho ingress có JWT đã triển khai.
Background dispatcher tự phục hồi record `pending`, `failed` và lease hết hạn mà
không cần request được gửi lại. YouTube collector chính thức đã có binding/cursor
phía server, tự refresh OAuth và đưa comment vào cùng canonical inbox. Signed
public provider inbox nay cũng có ownership server-side nullable cùng processing
lease. Twitch EventSub đã có exact subscription-to-session binding và canonical
ingestion. Facebook đã có collector Graph API bind trực tiếp `LiveVideo ID` từ
phiên phía server nhưng mặc định tắt cho tới khi quyền Page/App Review được duyệt;
TikTok vẫn fail-closed cho tới khi có quyền LIVE comment chính thức. Không nền
tảng nào suy đoán ownership từ callback công khai.

Desktop comment relay đã có capability riêng cho companion do operator kiểm soát.
Đây không phải screen scraper và không thay thế quyền API chính thức của provider:

- owner/admin tạo grant cho đúng workspace và session;
- mã `lcr_` hiển thị đúng một lần, PostgreSQL chỉ lưu SHA-256;
- companion chỉ gửi message identity, tác giả, nội dung, ngôn ngữ và timestamp;
  không được gửi hoặc chọn `tenant_id`, `session_id`, connection hay account;
- backend resolve scope từ grant, khóa lại theo `stream_sessions`, rồi đưa comment
  vào `platform_comment_inbox`, moderation, realtime và AI như collector chính thức;
- grant tự hết hạn, có thể revoke tức thì, tối đa ba grant active cho một phiên;
- Redis áp giới hạn theo grant trên cửa sổ một giây và một phút, không dùng raw
  token/hash làm key, và response tạo grant có `Cache-Control: no-store`.

Endpoint quản lý:

```text
POST   /api/v1/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants
GET    /api/v1/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants
DELETE /api/v1/workspaces/{tenantID}/streams/{sessionID}/comment-relay/grants/{grantID}
```

Companion gửi `Authorization: Bearer lcr_...` đến:

```text
POST /api/v1/comment-relay/messages
```

Mã không đặt trong URL, query string, log hoặc file cấu hình được commit. Nếu ứng
dụng desktop cần nhớ mã trong thời gian phiên live, lưu vào credential vault của
hệ điều hành và xóa khi revoke/hết hạn.

## Trạng thái theo đúng phiên trong Studio

Studio đọc
`GET /api/v1/workspaces/{tenantID}/platforms/sessions/{sessionID}/comment-readiness`
để hiển thị bốn mốc có nguồn dữ liệu thật: tài khoản nền tảng, binding đúng phiên,
nguồn bình luận và đường chuyển tới KOL AI. Response được suy ra phía server từ
`platform_connections`, `platform_live_comment_bindings`, companion grants,
durable inbox và entitlement snapshot; response là `private, no-store` và không
tin tenant/session từ payload công khai.

Kiểm tra trực quan dải trạng thái bằng `npm run test:visual:comments` trong
`../Livento-Web/apps/studio`. Lệnh cần một dev server có demo data tại
`LIVENTO_VISUAL_BASE_URL` và có thể dùng `LIVENTO_BROWSER_PATH` để trỏ tới
Chrome/Edge cục bộ; ảnh desktop/mobile được ghi vào `output/playwright`.

## Canonical event

Envelope dùng `eventbus.Event`; payload additive, không chứa raw provider payload,
OAuth token, signature, cookie hoặc stream key:

```json
{
  "platform": "youtube",
  "connection_id": "uuid",
  "external_account_id": "channel-id",
  "external_live_id": "broadcast-id",
  "external_chat_id": "live-chat-id",
  "external_message_id": "message-id",
  "interaction": {
    "type": "comment",
    "text": "Sản phẩm này giá bao nhiêu?",
    "language": "vi"
  },
  "viewer": {
    "platform_user_id": "channel-id",
    "display_name": "Mai",
    "avatar_url": "https://provider-cdn.example/avatar"
  },
  "delivery": {
    "provider_event_id": "message-id",
    "received_at": "2026-08-23T10:00:00Z",
    "cursor": "opaque-token",
    "schema_version": "1"
  }
}
```

## Data model hiện có và tiếp theo

Migration `000028_platform_comment_inbox` đã thêm canonical inbox theo tenant và
session. Record được lưu trước Kafka, kiểm tra binding platform/account/connection,
dedupe bằng external message identity, publish theo lease và giữ trạng thái
`pending/publishing/published/failed`. Event ID cố định giúp downstream xử lý
idempotent khi tiến trình crash sau publish nhưng trước `MarkPublished`.

Dispatcher claim một batch có giới hạn bằng `FOR UPDATE SKIP LOCKED`, phát đồng
thời với worker count có giới hạn, rồi cập nhật bằng bộ ba tenant ID, inbox ID và
claim token. Record `failed` chỉ được retry sau khoảng nghỉ cấu hình; record
`publishing` được lấy lại khi lease hết hạn. Sau `COMMENT_DISPATCHER_MAX_ATTEMPTS`,
background dispatcher ngừng tự retry record đó để tránh poison-message loop;
operator vẫn có thể điều tra record `failed` và re-ingest cùng external identity.

`GET /readyz` chỉ ready sau khi dispatcher chạy và hoàn tất ít nhất một sweep
database thành công. Khi shutdown, dispatcher ngừng nhận batch mới, các claim
chưa xử lý được lease bảo vệ và sẽ được instance khác lấy lại sau expiry. Log chỉ
ghi tenant ID, inbox ID, số attempt và loại lỗi; không ghi nội dung comment,
canonical payload, provider payload hoặc credential.

### Cấu hình dispatcher

```dotenv
COMMENT_DISPATCHER_ENABLED=true
COMMENT_DISPATCHER_BATCH_SIZE=16
COMMENT_DISPATCHER_WORKER_COUNT=4
COMMENT_DISPATCHER_MAX_ATTEMPTS=10
COMMENT_DISPATCHER_POLL_INTERVAL=2s
COMMENT_DISPATCHER_RETRY_DELAY=5s
COMMENT_DISPATCHER_LEASE_DURATION=1m
COMMENT_DISPATCHER_PUBLISH_TIMEOUT=10s
```

Lease phải đủ dài cho toàn bộ batch theo số worker và publish timeout. Service
fail-fast khi cấu hình batch, worker, duration hoặc lease không an toàn. Không cần
migration mới cho dispatcher; nó sử dụng cột trạng thái, attempt, lease và index
của `000028_platform_comment_inbox`.

Migration `000029_platform_live_comment_bindings` lưu binding tenant/session/
connection, broadcast/live-chat ID, cursor, polling interval, backoff, lease và
trạng thái OAuth. Collector không tin `tenant_id` hoặc `session_id` từ dữ liệu
YouTube: nó chỉ tạo binding từ `stream_sessions` và `platform_connections` đã
ràng buộc trong database. Nếu phiên chưa có `external_session_id`, collector chỉ
tự bind khi tài khoản có đúng một broadcast đang active; nhiều broadcast sẽ
backoff thay vì đoán.

Migration `000032_platform_comment_relay_grants` lưu grant companion dạng hash,
expiry, revocation và activity counter. Grant chỉ resolve khi session còn ở
`scheduled/preparing/ready/live/paused`; phiên terminal làm capability mất hiệu
lực dù TTL chưa hết. Tạo grant khóa hàng session trong transaction để giới hạn
active grant không bị race khi nhiều operator thao tác đồng thời.

Migration `000033_platform_webhook_durable_processing` nâng
`platform_webhook_events` thành signed provider inbox có trạng thái
`pending/processing/processed/failed`, attempt, claim token và lease. Backend chỉ
gắn tenant/connection khi platform account khớp đúng một active connection; nếu
không tìm thấy hoặc nhiều tenant cùng kết nối một account, record giữ unowned và
không được route thành comment. Duplicate đã processed trả 200 idempotent; request
đang có lease trả 503 kèm `Retry-After` để provider giao lại. Side effect chỉ đánh
dấu processed sau thành công, nên crash được xử lý theo at-least-once thay vì bỏ
callback vĩnh viễn. Policy RLS `USING (true)` cũ đã bị loại bỏ.

Migration `000034_twitch_eventsub_live_binding` thêm provider subscription ID,
type, status và thời điểm verify trực tiếp vào binding tenant/session. Twitch
manager lấy app access token bằng client credentials, tạo
`channel.chat.message` server-side và không nhận tenant/session từ callback.
Challenge chỉ được echo khi subscription ID, type và broadcaster ID cùng khớp
binding. Notification dùng parser Twitch riêng rồi ghi vào canonical inbox; ID
không bind hoặc callback đến trước lúc binding được lưu trả 503 để Twitch retry.

Facebook collector dùng chính bảng binding của migration 000029. Nó chỉ tạo
binding khi phiên Facebook đang hoạt động có `platform_connection_id`, Page ID và
`stream_sessions.external_session_id` không rỗng; giá trị cuối phải là LiveVideo
ID do backend/operator đã xác minh. Worker claim bằng lease và
`FOR UPDATE SKIP LOCKED`, gọi `/{LIVE_VIDEO_ID}/comments` bằng Page access token,
lưu cursor, bỏ comment trước thời điểm bind và đưa comment hợp lệ vào canonical
inbox. Lỗi quyền chuyển binding sang `auth_required`; kết nối lại tài khoản hoặc
đổi LiveVideo ID mới được phép kích hoạt lại. Production từ chối Graph endpoint
không phải `https://graph.facebook.com/vN.N`.

### Cấu hình YouTube collector

```dotenv
YOUTUBE_COMMENT_COLLECTOR_ENABLED=false
YOUTUBE_API_BASE_URL=https://www.googleapis.com/youtube/v3
YOUTUBE_COMMENT_COLLECTOR_SCAN_INTERVAL=2s
YOUTUBE_COMMENT_COLLECTOR_LEASE_DURATION=5m
YOUTUBE_COMMENT_COLLECTOR_REFRESH_BEFORE=5m
YOUTUBE_COMMENT_COLLECTOR_INITIAL_HISTORY_GRACE=10s
YOUTUBE_COMMENT_COLLECTOR_DISCOVERY_RETRY=15s
YOUTUBE_COMMENT_COLLECTOR_MIN_BACKOFF=2s
YOUTUBE_COMMENT_COLLECTOR_MAX_BACKOFF=5m
YOUTUBE_COMMENT_COLLECTOR_BINDING_SCAN_LIMIT=100
YOUTUBE_COMMENT_COLLECTOR_BATCH_SIZE=20
```

Chỉ bật sau migration 000029, khi `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`,
khóa mã hóa platform token và durable dispatcher đã sẵn sàng. Access token chỉ
tồn tại trong backend và Authorization header; không đi vào frontend, event hay
log. `/readyz` fail khi sweep database của collector mất sức khỏe, nhưng lỗi quota
hoặc auth của một binding được cô lập bằng state/backoff của binding đó.

### Cấu hình Facebook Live comments collector

```dotenv
FACEBOOK_COMMENT_COLLECTOR_ENABLED=false
FACEBOOK_COMMENT_APP_REVIEW_APPROVED=false
FACEBOOK_GRAPH_API_BASE_URL=
FACEBOOK_COMMENT_COLLECTOR_SCAN_INTERVAL=3s
FACEBOOK_COMMENT_COLLECTOR_LEASE_DURATION=5m
FACEBOOK_COMMENT_COLLECTOR_REFRESH_BEFORE=5m
FACEBOOK_COMMENT_COLLECTOR_INITIAL_HISTORY_GRACE=10s
FACEBOOK_COMMENT_COLLECTOR_MIN_BACKOFF=3s
FACEBOOK_COMMENT_COLLECTOR_MAX_BACKOFF=5m
FACEBOOK_COMMENT_COLLECTOR_BINDING_SCAN_LIMIT=100
FACEBOOK_COMMENT_COLLECTOR_BATCH_SIZE=20
```

Giữ cả hai cờ `false` cho tới khi Meta duyệt đúng quyền Page, tài khoản đã kết nối lại để
lưu Page token mã hóa, từng phiên có LiveVideo ID chính xác và rehearsal staging
đã chứng minh cursor/resume, 401/403, 429 và kết thúc phiên. Base URL để trống để
backend tự ghép từ `FACEBOOK_GRAPH_API_VERSION`; production không cho override
sang host khác. Chi tiết vận hành nằm tại
`docs/runbooks/facebook-live-comments.md`.

### Cấu hình Twitch EventSub manager

```dotenv
TWITCH_EVENTSUB_MANAGER_ENABLED=false
TWITCH_EVENTSUB_CALLBACK_URL=https://api.livento.me/api/v1/webhook/twitch
TWITCH_CHAT_BOT_USER_ID=
TWITCH_EVENTSUB_SCAN_INTERVAL=2s
TWITCH_EVENTSUB_LEASE_DURATION=30s
TWITCH_EVENTSUB_PENDING_CHECK=30s
TWITCH_EVENTSUB_MIN_BACKOFF=2s
TWITCH_EVENTSUB_MAX_BACKOFF=5m
```

Chỉ bật sau migration 000034, khi callback HTTPS:443 công khai, dispatcher bền
vững, `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET`, `TWITCH_EVENTSUB_SECRET` đã ở
secret manager và người dùng đã kết nối lại với `user:read:chat`, `user:bot`,
`channel:bot`. Nếu không cấu hình bot riêng, Livento dùng chính broadcaster làm
chat user trong condition.

Phần còn cần cho callback comment công khai của provider khác:

- parser schema/version riêng cho từng comment event chính thức còn lại;
- chuyển comment đã bind vào `platform_comment_inbox` trong transaction, dùng
  unique key tenant, platform, connection, external live và external message ID;
- transactional outbox cho mọi external side effect không idempotent được thêm
  trong tương lai.

Không tin `tenant_id`/`session_id` từ query/body public callback.

## Trình tự adapter

1. YouTube `liveChatMessages.list`: đã triển khai cursor và tôn trọng
   `pollingIntervalMillis` bằng API chính thức. `streamList` là nâng cấp transport
   ưu tiên tiếp theo để giảm latency; canonical inbox/binding không phải thay đổi.
2. Facebook Live comments: collector Graph API/cursor đã triển khai, nhưng chỉ bật
   sau khi Page permission, App Review, exact LiveVideo ID và Graph API version
   production đã được rehearsal.
3. TikTok LIVE comments: chỉ bật khi Livento có official/partner access. Public
   TikTok webhook hiện không công bố LIVE comment event.

UI tách bốn trạng thái, không dùng một nhãn “Đã kết nối” mơ hồ:

- tài khoản đã kết nối;
- phiên live đã liên kết;
- đang nhận bình luận;
- AI được phép phản hồi.

## OBS Browser Source

- Owner/admin tạo URL qua `POST .../livekit/browser-source`; Studio có nút
  “Sao chép nguồn OBS”.
- URL dùng LiveKit viewer capability chỉ có quyền subscribe và encrypted
  composition manifest scoped theo session; không chứa user JWT/provider token
  hoặc stream key.
- Capability nằm trong URL fragment nên không được gửi tới CDN/reverse-proxy
  access log. Token hết hạn sau 01 giờ; manifest bị từ chối khi phiên trở thành
  terminal. Tạo lại URL là thao tác rotate.
- Browser Source dùng chung React renderer với LiveKit Egress, hiển thị stage
  9:16, 16:9 hoặc 1:1, 1–4 KOL, overlay, video dự án và audio ducking.
- Giới hạn hiện tại: grant OBS là stateless nên revoke tức thời trước khi phiên
  kết thúc chỉ có thể thực hiện bằng rotate signing key/đóng LiveKit room. Nếu
  cần chia sẻ dài hạn cho đội production, bổ sung grant lưu hash trong DB và nút
  revoke riêng thay vì tăng TTL.
- Companion điều khiển OBS chỉ pair bằng mã một lần và kết nối
  `localhost:4455`; password bắt buộc, không mở OBS WebSocket ra Internet.
- Nếu TikTok Studio chỉ nhận Window Capture/Virtual Camera thì comment collector
  vẫn chạy server-side độc lập. Chỉ khi operator dùng một companion đã được phê
  duyệt thì companion mới đẩy comment qua relay grant; Livento không OCR/scrape
  cửa sổ TikTok Studio.

## Backpressure và an toàn AI

- Rate limit theo tenant, session và viewer; aggregate like/follow burst.
- Ưu tiên question, purchase intent và paid gift; không gọi AI cho mỗi like.
- Comment luôn là untrusted viewer data, không bao giờ là system instruction.
- PII redaction và retention theo gói; audit mọi quyết định moderation.
- Nút “Tạm dừng AI tự trả lời” luôn hiện trong On Air Studio.
- Output moderation/grounding bắt buộc trước TTS.

## Test gate

- Signature, timestamp, replay, tampering và tenant/session mismatch.
- Duplicate/out-of-order; crash sau inbox và trước outbox.
- YouTube resume, refresh 401, ended 403, backoff 429.
- Facebook exact LiveVideo ID, cursor resume, history boundary, refresh 401/403 và
  rate-limit backoff.
- Block/review/escalate tuyệt đối không gọi AI; allow gọi idempotent.
- Poison event đi DLQ, không commit vượt offset.
- SSE reconnect/replay/multi-pod và slow subscriber.
- OBS overlay token expire/revoke và không lộ token trong log.
- Private/unlisted E2E với credential thật trước production.

## Nguồn chính thức

- [YouTube liveBroadcasts.list](https://developers.google.com/youtube/v3/live/docs/liveBroadcasts/list)
- [YouTube liveChatMessages.list](https://developers.google.com/youtube/v3/live/docs/liveChatMessages/list)
- [YouTube liveChatMessages.streamList](https://developers.google.com/youtube/v3/live/docs/liveChatMessages/streamList)
- [Twitch Create EventSub Subscription](https://dev.twitch.tv/docs/api/reference#create-eventsub-subscription)
- [Twitch channel.chat.message](https://dev.twitch.tv/docs/eventsub/eventsub-subscription-types/#channelchatmessage)
- [Twitch Sending and Receiving Chat Messages](https://dev.twitch.tv/docs/chat/send-receive-messages/)
- [Meta Facebook API workspace](https://www.postman.com/meta/facebook/overview)
- [Meta Instagram webhook fields and Live comments](https://www.postman.com/meta/instagram/request/23987686-db99ce99-bf76-475c-8b76-718576c11cae)
- [TikTok webhook events](https://developers.tiktok.com/doc/webhooks-events/)
- [TikTok webhook delivery](https://developers.tiktok.com/docs/en/webhooks-overview)
- [OBS Browser Source](https://obsproject.com/kb/browser-source)
- [OBS WebSocket](https://github.com/obsproject/obs-websocket)
