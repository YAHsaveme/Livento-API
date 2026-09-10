# LiveAvatar LITE + Sandbox Runbook

## Mục tiêu

Livento dùng LiveAvatar ở chế độ `LITE`: pipeline hội thoại do Livento sở hữu
(LLM OpenAI-compatible + TTS OpenAI-compatible, AI Runtime v1 hoặc ElevenLabs trực tiếp), còn
LiveAvatar chỉ nhận PCM để render avatar và publish video/audio vào LiveKit.

LiveAvatar là renderer bổ sung trong `ai-connector-service`; nó không thay thế
AI Runtime hiện có và không yêu cầu thay đổi dự án `ai-livestream-commerce-vn`.

## Trust boundary

- `LIVEAVATAR_API_KEY`, khóa LLM và khóa TTS chỉ tồn tại trong secret store/env
  của `ai-connector-service`.
- Trình duyệt không gọi trực tiếp LiveAvatar, LLM hoặc TTS.
- Studio chỉ nhận LiveKit client token ngắn hạn từ bộ nhớ của connector.
- Session token, `ws_url`, LiveKit agent token và client token không được lưu DB,
  log, audit event hoặc analytics.
- DB chỉ lưu lifecycle tenant-safe tại migration `000023`.
- Mọi mutation LiveAvatar bắt buộc workspace role `owner` hoặc `admin`.

## Cấu hình

```dotenv
LIVEAVATAR_ENABLED=true
LIVEAVATAR_API_BASE_URL=https://api.liveavatar.com
LIVEAVATAR_API_KEY=<secret-store>
LIVEAVATAR_SANDBOX_DEFAULT=true
LIVEAVATAR_DEFAULT_AVATAR_ID=03f8332d-9046-42a1-bff3-3b2309f77b58
LIVEAVATAR_ALLOWED_WS_HOST_SUFFIXES=.liveavatar.com,.livekit.cloud

LIVEAVATAR_LLM_BASE_URL=https://llm-gateway.example/v1
LIVEAVATAR_LLM_API_KEY=<secret-store>
LIVEAVATAR_LLM_MODEL=<approved-model-id>

LIVEAVATAR_TTS_BASE_URL=https://tts-gateway.example/v1
LIVEAVATAR_TTS_API_KEY=<secret-store>
LIVEAVATAR_TTS_MODEL=<approved-voice-model-id>
```

Để dùng trực tiếp TTS service của dự án AI mà không sửa dự án đó, dùng adapter
typed theo contract hiện tại:

```dotenv
LIVEAVATAR_TTS_PROVIDER=ai-runtime-v1
LIVEAVATAR_TTS_BASE_URL=https://ai-tts.internal/v1
LIVEAVATAR_TTS_API_KEY=<backend-secret-store>
LIVEAVATAR_TTS_MAX_REFERENCE_WAV_BYTES=1048576
TTS_VOICE_OPERATION_LEASE=90s
TTS_VOICE_RECONCILE_INTERVAL=15s
TTS_VOICE_RECONCILE_BATCH_SIZE=20
TTS_VOICE_RECONCILE_MAX_ATTEMPTS=12
```

Adapter này gửi `text`, `response_format=pcm`, `sample_rate=24000` và header
`X-Tenant-Id`; nó không gửi các field OpenAI-compatible `input` hoặc `model`.
Tenant và stream session luôn lấy từ JWT/workspace/session đã xác thực cho từng
request. Khách hàng chỉ gửi Livento voice-profile UUID; backend phân giải sang
provider ID thuộc đúng tenant. Không còn tenant/profile/session toàn cục trong
biến môi trường.

Sau migration `000030`, owner/admin có thể tạo hồ sơ giọng bằng
`POST /api/v1/workspaces/{tenantID}/live-avatar/voice-profiles/` với
`Idempotency-Key`. Giọng clone nhận raw `audio/wav` hoặc `audio/x-wav` tối đa
1 MiB/30 giây; preset dùng `preset=true` và body rỗng. `GET` cùng đường dẫn liệt
kê hồ sơ active và `DELETE .../voice-profiles/{voiceProfileID}` xóa hồ sơ. API
chỉ trả Livento UUID, không trả provider profile ID.

`speak` và `chat` nhận `voice_profile_id` là Livento UUID tùy chọn. Backend luôn
resolve bằng tenant đã xác thực trước khi gọi TTS. Studio lưu lựa chọn theo dự
án, chỉ gửi Livento UUID và giữ nguyên `Idempotency-Key` khi người dùng thử lại
cùng một yêu cầu tạo giọng.

Migration `000031` bổ sung operation/outbox và lease cho provisioning. Reconciler
chỉ tự retry preset vì upstream seed preset hỗ trợ request identity ổn định, hoặc
GET-verify khi provider ID đã được ghi bền vững. Clone upstream sinh ID ngẫu
nhiên, không có idempotency/correlation key và không có list theo tenant; vì vậy
timeout/crash với kết quả chưa biết luôn chuyển `operator_review`, tuyệt đối không
tự replay hoặc TTL-mark failed. Bảng operation không lưu WAV tham chiếu.

Readiness của `ai-connector-service` chỉ xanh sau sweep đầu tiên. On-call có thể
đọc trạng thái tổng hợp, không lộ tenant/profile/provider ID:

```bash
curl -fsS \
  -H "X-Livento-Internal-Secret: $AI_RUNTIME_OPERATOR_SECRET" \
  http://ai-connector-service:8006/internal/v1/tts-voice-reconciliation/status
```

Nếu `operator_review > 0`, không tạo lại clone. Đối chiếu log/provider support
theo request time và tenant trong kênh vận hành riêng; chỉ khi chứng minh provider
không tạo profile mới được đóng operation theo runbook sự cố đã phê duyệt. Nếu
không thể chứng minh, giữ quarantine và yêu cầu xử lý thủ công có audit.

Để dùng ElevenLabs trực tiếp, thay ba biến TTS OpenAI-compatible ở trên bằng:

```dotenv
LIVEAVATAR_TTS_PROVIDER=elevenlabs
LIVEAVATAR_ELEVENLABS_BASE_URL=https://api.elevenlabs.io
LIVEAVATAR_ELEVENLABS_API_KEY=<backend-secret-store>
LIVEAVATAR_ELEVENLABS_VOICE_ID=<your-elevenlabs-voice-id>
LIVEAVATAR_ELEVENLABS_MODEL_ID=eleven_flash_v2_5
LIVEAVATAR_ELEVENLABS_SPEED=1.15
```

Connector gọi endpoint ElevenLabs với `output_format=pcm_24000`, sau đó kiểm tra
raw PCM 16-bit trước khi gửi âm thanh cho LiveAvatar. Khóa ElevenLabs chỉ được
đọc bởi backend và tuyệt đối không đặt trong biến `VITE_*`.

Giọng mặc định là **Tuấn Anh**, nam trầm và uy tín cho nội dung bất động sản.
Backend ép `language_code=vi`, tốc độ `1.15`, stability `0.68`, similarity `0.80`
và style `0.12`. ElevenLabs chỉ chấp nhận tốc độ từ `0.7` đến `1.2`; connector
tự đưa giá trị ngoài khoảng về cấu hình an toàn `1.15`.

Không tạo bất kỳ biến `VITE_LIVEAVATAR_*` nào. Mọi biến `VITE_*` được đóng gói
vào JavaScript công khai.

Endpoint TTS ở `localhost` chỉ hoạt động khi TTS và `ai-connector-service` chạy
trên cùng network namespace. Với Docker, dùng tên service nội bộ; với backend
cloud, dùng private service DNS hoặc HTTPS endpoint ổn định.

TTS phải hỗ trợ `POST /v1/audio/speech`, nhận `response_format: pcm` và trả:

- raw signed PCM 16-bit little-endian, mono, 24 kHz; hoặc
- WAV PCM đúng các thông số trên (connector sẽ bỏ WAV header).

MP3/MPEG và WAV sai sample rate/channel/bit depth bị từ chối.

## Sandbox

Sandbox bắt buộc:

- `is_sandbox: true`;
- avatar ID do LiveAvatar công bố cho Sandbox;
- thời lượng xấp xỉ một phút;
- không tiêu credits.

Chỉ cần `LIVEAVATAR_API_KEY` để mở renderer Sandbox và quan sát chuyển động
idle thật qua LiveKit. LLM không bắt buộc nếu chưa dùng hội thoại. TTS chỉ bắt
buộc khi gọi thao tác phát giọng và đồng bộ môi; health endpoint báo riêng
`llm_configured` và `tts_configured` để giao diện không đánh đồng ba khả năng này.

Khi chuyển sang production, đặt `LIVEAVATAR_SANDBOX_DEFAULT=false`. Cấu hình mặc
định hiện dùng avatar công khai 1080p **Graham in Black Suit**. Khi avatar riêng
của doanh nghiệp đã được LiveAvatar tạo/duyệt, chỉ cần thay
`LIVEAVATAR_DEFAULT_AVATAR_ID` trong secret manager. Avatar ID không được nhập từ
trình duyệt; backend tự chọn ID để tránh lộ cấu hình và tránh chọn nhầm avatar.

Luồng kiểm thử:

1. Chạy migration `000023`.
2. Cấu hình secret backend và bật `LIVEAVATAR_ENABLED=true`.
3. Khởi động/restart `ai-connector-service`.
4. Kiểm tra `GET /api/v1/workspaces/{tenantID}/live-avatar/health`.
5. Mở Professional Studio, chọn stream ở trạng thái `preparing`, `ready`,
   `live` hoặc `paused`.
6. Chọn **Mở Sandbox**; connector tạo token, start provider session, mở
   WebSocket và chờ `session.state_updated=connected`.
7. Preview dùng LiveKit token được trả ngay sau khi kết nối.
8. Thử **Đọc trực tiếp**, **Hỏi LLM & phát**, listening và interrupt.
9. Dừng avatar hoặc xác nhận phiên tự đóng sau giới hạn Sandbox.

## API Livento

- `GET .../live-avatar/health`
- `GET .../live-avatar/sessions/{streamSessionID}/`
- `POST .../start`
- `GET .../media`
- `POST .../speak`
- `POST .../chat`
- `POST .../interrupt`
- `POST .../listening/start`
- `POST .../listening/stop`
- `POST .../stop`

Contract đầy đủ: `docs/openapi/liveavatar-integration.openapi.yaml`.

## Audio/WebSocket

Mỗi utterance dùng duy nhất một `event_id`:

1. chunk đầu 600 ms;
2. các chunk tiếp theo 1 giây;
3. tất cả gửi bằng `agent.speak`;
4. luôn kết thúc bằng `agent.speak_end`;
5. gửi `session.keep_alive` định kỳ.

Connector chỉ chấp nhận `wss://` và host thuộc allowlist. `ws://localhost` chỉ
có thể bật trong development bằng cờ riêng và bị vô hiệu hóa ở production.

## Firewall

Cho phép outbound tối thiểu theo tài liệu LiveAvatar:

- `api.liveavatar.com`: TCP 443;
- `*.livekit.cloud`: TCP 443;
- `*.turn.livekit.cloud`: TCP 443;
- `*.host.livekit.cloud`: UDP 3478;
- khuyến nghị UDP 50000–60000 và TCP 7881 cho media.

Không mở inbound WebSocket công khai cho provider; connector chủ động tạo
outbound connection.

## Vận hành và scale

Managed transport state hiện nằm trong bộ nhớ connector. Vì vậy:

- route LiveAvatar của một session phải sticky vào cùng connector instance; hoặc
- production nhiều replica cần chuyển transport registry sang coordinator có
  session affinity/ownership.

Nếu instance restart, token không thể khôi phục từ DB. Studio sẽ thấy
`LIVEAVATAR_TRANSPORT_UNAVAILABLE`, operator phải stop provider session và tạo
session mới với idempotency key mới.

## Production gate

- Khóa từng xuất hiện trong chat/ảnh/log phải rotate trước khi dùng.
- Migration `000023` đã chạy và backup/snapshot đã xác nhận.
- LLM/TTS/LiveAvatar keys nằm trong secret manager, không nằm trong Vercel.
- TTS production dùng private DNS hoặc HTTPS; không dùng tunnel tạm thời.
- WebSocket host allowlist và firewall đã review.
- `APP_ENV=production`, `LIVEAVATAR_ENABLED=true`,
  `LIVEAVATAR_SANDBOX_DEFAULT=false` và `LIVEAVATAR_DEFAULT_AVATAR_ID` sau khi có
  avatar production.
- Chạy unit, race, contract, frontend build, compose/nginx validation và secret
  scanning.
- Rehearsal private/unlisted hoàn tất trước khi egress sang TikTok/YouTube/Meta.

## Rollback

1. Đặt `LIVEAVATAR_ENABLED=false`.
2. Dừng session còn hoạt động từ Studio/provider.
3. Restart `ai-connector-service`.
4. Studio và AI Runtime cũ tiếp tục hoạt động độc lập.
5. Không chạy down migration nếu còn cần lịch sử audit; down migration sẽ xóa
   bảng `liveavatar_sessions`.
