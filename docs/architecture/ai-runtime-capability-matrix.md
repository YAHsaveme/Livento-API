# Ma trận tích hợp AI Runtime

Tài liệu này đối chiếu read-only giữa Livento và dự án AI Runtime tại
`D:\Dự án Livento\LIVENTO\ai-livestream-commerce-vn`. Livento không import mã Python,
không ghi database của AI Runtime và không sửa dự án AI. Livento là control
plane đa tenant; AI Runtime là execution/media plane.

Nguồn AI Runtime đang được đối chiếu tại commit
`eead8f2e211b77c4c40e925c7c8e6d7284634684`. OpenAPI v1 có SHA-256
`a9669f322a904efc33521827c9e20ecc1c75dc5b9112517507300afba84a0a19` và không
đổi so với mốc đã xác minh trước `6ff71f39f6139d31206893a38523e1d8d59e8191`.
Manifest máy-đọc nằm tại `ai-runtime-compatibility.json`; chạy công cụ read-only
sau mỗi lần dự án AI đổi commit:

```powershell
.\scripts\production\Test-LiventoAIRuntimeCompatibility.ps1
```

## Hợp đồng đã kết nối

| Năng lực AI Runtime | API upstream chuẩn | Facade tenant-safe của Livento | Cách dùng |
|---|---|---|---|
| Health | `GET /health/live` | `GET /workspaces/{tenant}/ai-runtime/health` | Liveness của AI Runtime; endpoint vận hành nằm ngoài `/api/v1` |
| Deep readiness | `GET /health/ready` | `GET /workspaces/{tenant}/ai-runtime/ready` | Chặn khởi động khi execution plane chưa sẵn sàng |
| Start session | `POST /api/v1/sessions` | `POST .../sessions/{stream}/start` | Owner/admin, idempotency, budget guard, stream/host binding |
| Session state | Không có public GET tương ứng | `GET .../sessions/{stream}` đọc mapping bền vững của Livento | Livento là source of truth của lifecycle |
| Say / interrupt / stop | `POST .../say`, `/interrupt`, `/stop` | Các đường dẫn cùng tên trên facade; `generate=false` đọc nguyên văn nội dung đã duyệt | Điều phối trực tiếp từ phòng vận hành |
| Platform events | `POST .../events` | `POST .../events` | Contract chuẩn cho comment/join/follow/like; tối đa 100 event, event ID idempotent |
| Compatibility input | Không còn `/chat` hay `/ingest` chuẩn | Livento vẫn nhận `/chat`, `/ingest`, rồi chuyển nội bộ sang `/events` | Chỉ dành cho client cũ; code mới dùng `/events` |
| Attach catalog | `POST .../attach` | `POST .../attach`, `POST .../catalog/prepare` | Snapshot sản phẩm được duyệt, tenant-scoped |
| Run plan | `POST .../plan/create` | `POST .../plan/create` | Opening, selling tasks, closing và persona |
| Runtime tuning | `PATCH .../config` | `PATCH .../config` | Chỉ các field/range AI Runtime thật sự hỗ trợ |
| Approved script binding | `PUT .../script-set` | `PUT .../script-set` | Gắn script set đã duyệt vào runtime đang active |
| Media token primary | `POST /api/v1/media/livekit/room/{id}` | `POST .../media/token` | Tương thích client cũ; token viewer ngắn hạn |
| Media sources 1–4 KOL | Một lần mint cho từng runtime session | `POST .../media/sources` | URL/token ngắn hạn theo cast position; không trả room/provider ID, không lưu DB/log |
| Avatar CRUD | `/avatars`, `/avatars/{id}` | `/workspaces/{tenant}/ai-runtime/avatars` | Mapping tenant-owned che runtime avatar ID |
| Idle regenerate | `POST .../idle/regenerate` | API cùng tên | Owner/admin |
| Control WebSocket | `WS /ws/control/{id}` | Event bridge → Kafka `ai.runtime.control.event` | Browser nhận qua realtime gateway của Livento |
| Engine/admin health | `/engines*`, `/admin/*` | `/internal/v1/ai-runtime/*` | Chỉ platform operator secret |

Frontend có client typed cho `/events`, `/config`, `/script-set`. Khi một dự án
được lưu với `metadata.ai_runtime_config` hoặc
`metadata.ai_runtime_script_set_id`, Studio tự áp dụng sau khi start; nếu một
bước thất bại, Livento stop runtime vừa tạo để tránh phiên hoạt động nửa cấu hình.

## Data Studio và script authoring

AI Runtime còn có `/entities*` và `/script-sets*`. Các kho này hiện là tài nguyên
toàn cục trong execution plane, không mang tenant identity. Livento không raw
proxy chúng vì làm vậy sẽ cho workspace đọc/sửa entity hoặc script của workspace
khác.

- Product/entity input của khách hàng tiếp tục được quản lý trong catalog
  tenant-scoped của Livento, rồi map sang `attach` khi chuẩn bị phiên.
- Livento chỉ bind một `script_set_id` đã được platform pipeline duyệt và ghi vào
  metadata dự án; browser không được tự duyệt hoặc đọc toàn bộ script store.
- Khi AI Runtime bổ sung namespace tenant chính thức, có thể mở facade authoring
  sau khi thêm mapping và authorization; không được mở bằng proxy trong suốt.

Commit `eead8f2` đã làm Workbench bám sát OpenAPI, bảo toàn identity của version,
gate, approval và SSE reconnect tốt hơn, nhưng không thêm tenant namespace cho
entity/script store. Vì vậy ranh giới này vẫn giữ nguyên: Livento có thể bind
`script_set_id` đã được platform pipeline duyệt, nhưng không public raw
`/entities*` hay `/script-sets*` cho browser khách hàng.

Đây là ranh giới cách ly bắt buộc, không phải thiếu kết nối kỹ thuật.

## Media, Studio và recording

Media tạo từ AI đi vào `generation_artifacts` và `stream_session_assets` của
Livento. Media do khách hàng upload dùng presigned S3 URL, server kiểm tra HEAD
trước khi đánh dấu ready. Project lưu cast, script, background, project video,
audio, playback config và timeline attachment; duplicate tạo draft an toàn và
loại bỏ destination/runtime/egress cũ.

LiveKit Egress dùng `studio-layout.html` của Livento khi phiên có composition
asset hoặc nhiều KOL. Stream service phát hành manifest capability ngắn hạn, chỉ
có title, cast tối thiểu, playback, URL media tạm và token cohost vừa mint; không
có tenant ID, storage key, provider config, actor, provider session ID hoặc
credential dài hạn. Renderer chỉ báo ready khi đủ track thật, vì vậy background,
project video, overlay, audio và 1–4 KOL xuất hiện trong broadcast/recording thật,
không chỉ trong preview.

Recording MP4 luôn dùng S3 credential phía server. Khi hoàn tất, output được
reconcile thành video artifact ready trong thư viện để tái sử dụng hoặc loop
24/7. Stop/update egress luôn xác minh egress thuộc đúng room của stream.

## Schema ownership

AI Runtime tự sở hữu runtime session, entity/script stores, Director state,
viewer/event reduction và telemetry. Livento tự sở hữu:

- `ai_runtime_sessions`, `ai_runtime_avatars`, `liveavatar_sessions`;
- stream session/cast/project metadata và create idempotency;
- product/catalog/claim/price/inventory tenant-scoped;
- `generation_artifacts`, `stream_session_assets` và playback timeline;
- platform connection, encrypted broadcast destination, moderation, analytics,
  usage/budget và audit.

## Ranh giới production

- Browser chỉ gọi Livento; không nhận backend/admin token, LiveKit secret,
  LiveAvatar/LLM/TTS key, S3 credential hoặc provider session ID.
- Engine swap, debug/mock endpoint, raw AI database và provider WebSocket không
  được public cho tenant.
- Production dùng `APP_ENV=production`, CORS allowlist, viewer/admin token tách
  biệt, `DEBUG_ENABLED=0`, Redis/sticky affinity theo yêu cầu của AI Runtime.
- Readiness chuẩn của AI Runtime phải trả HTTP 503 khi dependency, engine,
  provider composition hoặc store bắt buộc chưa sẵn sàng. `ai-connector-service
  /readyz` truyền điều kiện này thành release gate, không suy diễn thành công từ
  một JSON body có `ok=false`.
- Deployment AI Runtime phải dùng `rediss://` trong production, Postgres từ xa
  có `sslmode=require|verify-ca|verify-full`, auth route fail closed và logical
  quota dùng Redis chung khi chạy nhiều replica. IP chỉ là fallback dưới trusted
  proxy policy; identity đã xác thực được ưu tiên.
- Provider/BYOK phải compose client remote thật và đặt desired capacity của
  self-host capability không dùng về 0. Avatar self-host stub không được báo
  production-ready. VieNeu mặc định tải model qua SDK/provider path, không ép S3,
  AWS CLI hoặc offline bootstrap.
- AI TTS production phải đặt `TTS_VOICE_STORE_URI` tới store bền vững, ví dụ
  `s3://bucket/prefix`; `file://` chỉ dành cho dev/test. Khi Livento gọi trực tiếp
  AI TTS voice API, `LIVEAVATAR_TTS_API_KEY` phía Livento phải khớp
  `TTS_AUTH_TOKEN` phía AI TTS và chỉ tồn tại trong secret store.
- Direct RTMP URL và `custom_base_url` từ client bị từ chối. Broadcast destination
  được giải mã service-to-service; output trả về luôn che stream key.
- Phải cấu hình `STUDIO_EGRESS_LAYOUT_URL`, secret ký tối thiểu 32 ký tự, S3
  internal/public endpoint riêng, `AI_RUNTIME_MEDIA_SECRET` tách khỏi operator
  secret, `AI_CONNECTOR_INTERNAL_SECRET` tương ứng và chạy migration đến version 27.

## Trạng thái xác minh

Ma trận xác nhận contract trong mã nguồn, test và production build của Livento,
đồng thời đã chạy probe read-only thành công trên AI Runtime commit `eead8f2`.
Kiểm thử runtime cô lập ngày 2026-08-28 xác nhận control API và WebSocket cơ bản
hoạt động, nhưng phát hiện Director có thể lỗi speech pipeline nền trong khi
`/health/ready` vẫn trả 200. Vì vậy HTTP readiness không đủ để duyệt release:
phải chạy Studio production E2E canary đã đăng ký SSE trước khi gửi một
`viewer.comment`, rồi nhận `coordinator.speak_finished` với một action trả lời và
`state=completed`. Việc `/say` chỉ trả accepted không thay thế được bằng chứng
comment-to-speech này; `speak_failed`, `terminal_failure` hoặc timeout đều chặn
release. Quy trình thực thi và cleanup nằm trong
`docs/runbooks/studio-production-e2e.md`. Báo cáo bằng chứng máy-đọc nằm tại
`docs/architecture/ai-runtime-read-only-audit-2026-08-28.json`.

Ma trận không khẳng định hạ tầng production bên ngoài đang online. Việc triển
khai thật vẫn cần database, AI Runtime, LiveKit/Egress, object storage, secret
manager và domain HTTPS được cấu hình đúng.
