# Livento và AI Livestream Runtime

## Phạm vi

Tài liệu này mô tả contract đã được đối chiếu trực tiếp với source của
`ai-livestream-commerce-vn`. Livento là control plane đa tenant; dự án AI là
runtime render/director/voice. Dự án AI không bị sửa để thực hiện tích hợp này.

Các bất biến:

- Browser/app chỉ gọi Livento API Gateway, không gọi AI runtime trực tiếp.
- Livento giữ tenant, quyền truy cập, stream, AI host/config, catalog, kiểm duyệt,
  ngân sách, TikTok credential và audit.
- AI runtime chỉ nhận runtime session ID, runtime avatar ID và snapshot sản phẩm
  tối thiểu cần thiết.
- `BACKEND_API_TOKEN`, `ADMIN_API_TOKEN`, token WebSocket và token nền tảng
  không được trả về frontend hay ghi vào database.
- LiveKit client token chỉ được chuyển tiếp trong response `private, no-store`
  khi caller chủ động yêu cầu; token không được lưu hoặc ghi log. Media source
  multi-KOL không trả provider session/room ID.
- TikTok access/refresh token và stream key chỉ đi giữa platform connector,
  stream service và LiveKit egress; AI runtime không nhận các secret này.

## API hiện có của AI runtime

Prefix upstream là `/api/v1`. `viewer` dùng bearer token `BACKEND_API_TOKEN`;
`admin` dùng bearer token `ADMIN_API_TOKEN`. Health công khai không dùng token.

| Nhóm | Upstream API | Tác dụng | Livento facade |
|---|---|---|---|
| Health | `GET /health/live`, `/health/ready` | Liveness/readiness và trạng thái engine | `GET .../ai-runtime/health`, `/ready` |
| Session | `POST /sessions` | Tạo phiên AI + LiveKit room/token | `POST .../sessions/{streamID}/start` |
| Session | `POST /sessions/{id}/say` | Ép host phát một câu | `POST .../say` |
| Session | `POST /sessions/{id}/interrupt` | Ngắt lượt nói hiện tại | `POST .../interrupt` |
| Session | `POST /sessions/{id}/stop` | Dừng runtime session | `POST .../stop` |
| Catalog | `POST /sessions/{id}/attach` | Gắn snapshot sản phẩm | `POST .../attach` cho advanced owner/admin; Studio dùng `.../catalog/prepare` |
| Audience events | `POST /sessions/{id}/events` | Nạp canonical comment/join/follow/like envelope | `POST .../events`; `/ingest` và `/chat` chỉ là compatibility facade được normalize nội bộ |
| Runtime config | `PATCH /sessions/{id}/config` | Tuning Director theo range upstream | `PATCH .../config`, owner/admin |
| Script binding | `PUT /sessions/{id}/script-set` | Gắn script set đã duyệt | `PUT .../script-set`, owner/admin |
| Plan | `POST /sessions/{id}/plan/create` | Tạo opening/selling/closing run plan | `POST .../plan/create`; lifecycle/Studio ưu tiên approved catalog preparation |
| Media | `POST /api/v1/media/livekit/room/{id}` | Mint LiveKit token mới cho một provider session | `POST .../media/token` (primary legacy) và `POST .../media/sources` (đủ cast) |
| Avatar | CRUD `/avatars` | Tạo/quản lý avatar runtime | CRUD `.../ai-runtime/avatars` với mapping tenant |
| Avatar | `POST /avatars/{id}/idle/regenerate` | Tái tạo idle frames | `POST .../idle/regenerate` |
| Events | `WS /ws/control/{id}?token=...` | Event director/avatar/engine | Bridge server-side → Kafka `ai.runtime.control.event` |
| Operator | `/engines*`, `/admin/config`, `/admin/health` | Trạng thái/swap LLM, TTS, preset | Chỉ `/internal/v1/ai-runtime/*` |

AI runtime còn có `WS /ws/platform/{id}`, nhưng Livento không đưa token đó cho
browser. Chat nền tảng đã có pipeline chuẩn hóa, idempotency, moderation và
budget của Livento, sau đó ai-connector gọi hợp đồng chuẩn HTTP `/events`.

## Schema ánh xạ

### Session

| Livento | AI runtime | Quy tắc |
|---|---|---|
| `stream_sessions.id` | Không gửi trực tiếp làm AI ID | Livento lưu mapping riêng |
| `ai_runtime_sessions.runtime_session_id` | `session_id` | ID opaque do AI tạo |
| `ai_runtime_avatars.runtime_avatar_id` | `avatar_id` | Không lộ qua public JSON |
| `is_sandbox` | `is_sandbox` | Mặc định theo môi trường |
| `livekit_url` | `livekit_url` | URL được lưu; token không lưu |

Một `stream_session` có 1–4 cast member. Vì AI runtime hiện tạo đúng một avatar
trong một LiveKit room cho mỗi `POST /sessions`, ai-connector tạo một provider
session cho từng member, giữ primary trong các cột tương thích cũ và lưu danh
sách member nội bộ trong metadata đã che khỏi public JSON. Nếu bất kỳ member nào
khởi động hoặc mint media lỗi, Livento dừng toàn bộ member đã tạo và đánh dấu
logical session `failed`; không phát đội hình thiếu người.

`ai_runtime_sessions` có unique theo `(tenant_id, stream_session_id)` và
`(tenant_id, idempotency_key)`. Request start được băm SHA-256; cùng key nhưng
khác payload trả `409`. Chuyển trạng thái dùng compare-and-swap để ngăn retry
đồng thời tạo lại cùng một đội hình provider session.

Trước side effect tạo provider session, Livento budget service đánh giá workload
`ai_runtime_session` theo tổng provider-seconds (thời lượng schedule nhân số
member) và chi phí audio/video. Runtime
hiện không có downgrade profile an toàn; quyết định `lock` hoặc `downgrade` đều
fail-closed. Reservation được release nếu provider start hoặc DB mapping thất bại.

### Product

AI `ProductIn` gồm:

`id`, `name`, `description`, `price`, `original_price`, `promotion`, `colors`,
`sizes`, `material`, `shipping`, `warranty`, `in_stock`, `stock_total`,
`ref_image`, `features`.

Nguồn Livento:

- `stream_session_products` xác định sản phẩm và thứ tự trong live.
- `product_catalog_items` cung cấp định danh, mô tả, ảnh và AI notes.
- `product_variants` cung cấp màu/kích thước và fallback price/inventory.
- `product_inventory_snapshots` cung cấp tồn kho mới nhất.
- `product_claims` chỉ được đọc khi `status='approved'` và còn hiệu lực.
- live price/promotion của session ghi đè catalog khi tồn tại.

AI runtime định nghĩa `price` là số nguyên VND và không có trường currency.
Vì vậy Livento chỉ gửi giá khi currency là `VND`/`VNĐ` và amount là số nguyên
`int64`; currency khác, số lẻ hoặc overflow sẽ bị bỏ qua để AI không công bố
giá sai.

## Luồng lifecycle

```mermaid
sequenceDiagram
    participant App as Livento App
    participant Stream as stream-service
    participant Kafka
    participant Connector as ai-connector-service
    participant AI as AI runtime
    participant LK as LiveKit
    participant TT as TikTok RTMP

    App->>Stream: Prepare stream session
    Stream->>Kafka: stream.session.prepare_requested
    Kafka->>Connector: tenant + stream + event_id
    loop từng cast member theo position
        Connector->>AI: POST /api/v1/sessions (avatar riêng)
        AI->>LK: Create/publish một AI room
        AI-->>Connector: runtime session + LiveKit URL/token
    end
    Connector->>AI: Attach approved catalog snapshot
    Connector->>AI: Create run plan
    Connector->>Stream: POST /internal/ai/runtime-ready
    Stream-->>App: status=ready
    App->>Stream: Start managed room-composite egress
    Stream->>Connector: Mint short-lived secondary media sources
    Stream->>LK: Renderer nối primary room + các cohost room
    LK->>TT: RTMPS output
    Stream->>Kafka: stop/ended/canceled/failed
    Kafka->>Connector: terminal event
    Connector->>AI: POST /sessions/{id}/stop
```

Nếu bất kỳ AI cast start, attach catalog hoặc create plan thất bại, session Livento chuyển
`failed`; hệ thống không phát sang một LiveKit room sai. Stop/terminal event là
idempotent ở lớp Livento.

`/internal/ai/runtime-ready` và `/internal/ai/runtime-failed` trả `409` cho mọi
từ chối cuối cùng (`STALE_GENERATION`, `READINESS_EVIDENCE_REQUIRED`,
`FACEBOOK_LIVE_BINDING_REQUIRED`, `PLATFORM_BINDING_FORBIDDEN`); ai-connector
không thử lại `409`. Khi binding Facebook Live đang bị P0-FB-009 khóa, `runtime-ready`
nhận `503 FACEBOOK_LIVE_BINDING_BUSY` để broker giao lại sự kiện. Chỉ chuyển sang
`preparing`/`ready`/`live` mới khóa binding; `runtime-failed` và các chuyển kết thúc
đọc binding không khóa nên không bị writer 009 chặn.

## Event và realtime

ai-connector giữ WebSocket tới AI ở backend. Mỗi event được bọc bằng canonical
event envelope:

```json
{
  "event_type": "ai.runtime.control.connected",
  "tenant_id": "tenant UUID",
  "session_id": "Livento stream UUID",
  "correlation_id": "AI runtime session ID",
  "payload": {
    "ai_session_id": "opaque runtime ID",
    "event": {}
  }
}
```

Topic mặc định là `ai.runtime.control.event`. Realtime gateway có thể phát topic
này qua kênh authenticated SSE/WebSocket hiện có của Livento.

Director/say/events/script hiện nhắm primary session để một bình luận không bị
đọc lặp bởi cả đội hình. Các cohost là provider session/video thật và phát idle
motion; orchestration hội thoại đa vai cần một policy Director riêng trước khi
được bật, không được fan-out mù mọi câu sang 2–4 session.

## Khoảng trống upstream đã cô lập

Generation job cũ của Livento từng gọi `/v1/generation/jobs`. API này không tồn
tại trong source AI runtime hiện tại. Phần realtime session/chat/catalog đã dùng
contract thật; API đọc lịch sử generation/webhook cũ vẫn được giữ để không phá
dữ liệu hiện hữu, nhưng tạo job mới mặc định fail-fast với mã
`AI_GENERATION_UNAVAILABLE`. Chỉ bật `AI_RUNTIME_GENERATION_ENABLED=true` sau khi
đã có contract upstream tương thích và contract test xác nhận endpoint thật.

AI avatar store hiện là global/in-memory. Livento bọc nó bằng mapping tenant và
không bao giờ dùng API list toàn cục để trả dữ liệu công khai. Độ bền avatar thật
vẫn phụ thuộc persistence của AI runtime.
