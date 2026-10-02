# AI Runtime Integration Runbook

## Mục tiêu

Chạy Livento như control plane và kết nối tới một deployment riêng của
`ai-livestream-commerce-vn`, không sửa source hoặc chia sẻ database với runtime.

Contract public đầy đủ nằm tại
`docs/openapi/ai-runtime-integration.openapi.yaml`; thiết kế và API inventory
nằm tại `docs/architecture/ai-runtime-integration.md` và ma trận đối chiếu
read-only toàn dự án AI nằm tại
`docs/architecture/ai-runtime-capability-matrix.md`.

## Khóa tương thích nguồn AI Runtime

Livento hiện khóa nguồn đã review tại commit
`eead8f2e211b77c4c40e925c7c8e6d7284634684` và OpenAPI SHA-256
`a9669f322a904efc33521827c9e20ecc1c75dc5b9112517507300afba84a0a19` trong
`docs/architecture/ai-runtime-compatibility.json`. Trước mỗi release hoặc sau
khi dự án AI đổi commit, chạy:

```powershell
.\scripts\production\Test-LiventoAIRuntimeCompatibility.ps1
```

Probe chỉ dùng `git status`, `git rev-parse`, đọc file và SHA-256; nó không ghi
hay chạy mã từ dự án AI. Commit/hash hoặc invariant lệch sẽ fail để buộc review
lại adapter, schema và chính sách vận hành phía Livento.

## Chuẩn bị

1. Apply toàn bộ migration Livento đến `000027_ai_runtime_tenant_integrity`;
   chuỗi này bao gồm control plane, cast 1–4 KOL, create idempotency và ràng
   buộc tenant cho host/config/avatar/runtime session.
2. Chạy AI runtime riêng và kiểm tra:

```http
GET {AI_RUNTIME_BASE_URL}/health/ready
```

3. Cấu hình cùng LiveKit deployment/host mà AI runtime đang publish. Livento
   stream service cần LiveKit API key/secret để room-composite egress.
4. Không commit token thật vào `.env`, compose hoặc Kubernetes manifest.

## Biến môi trường

### ai-connector-service

```dotenv
AI_RUNTIME_BASE_URL=http://ai-runtime:8800
AI_RUNTIME_VIEWER_TOKEN=<AI BACKEND_API_TOKEN>
AI_RUNTIME_ADMIN_TOKEN=<AI ADMIN_API_TOKEN>
AI_RUNTIME_OPERATOR_SECRET=<random internal operator secret>
AI_RUNTIME_MEDIA_SECRET=<separate random internal media secret>
AI_RUNTIME_TIMEOUT=30s
AI_CONNECTOR_WRITE_TIMEOUT=60s

AI_RUNTIME_SESSION_SANDBOX=false
AI_RUNTIME_LIFECYCLE_CONSUMER_ENABLED=true
AI_RUNTIME_LIFECYCLE_CONSUMER_GROUP_ID=ai-connector-runtime-lifecycle
AI_RUNTIME_LIFECYCLE_TOPICS=stream.session.prepare_requested,stream.session.stop_requested,stream.session.ended,stream.session.canceled,stream.session.failed

AI_RUNTIME_EVENT_BRIDGE_ENABLED=true
AI_RUNTIME_WS_RETRY_MIN=1s
AI_RUNTIME_WS_RETRY_MAX=30s
AI_RUNTIME_WS_RESUME_LIMIT=500

AI_RUNTIME_CATALOG_MAX_PRODUCTS=20
AI_RUNTIME_CATALOG_CLAIMS_PER_PRODUCT=8
AI_RUNTIME_CATALOG_VARIANTS_PER_PRODUCT=20
AI_RUNTIME_AUTO_CREATE_PLAN=true

STREAM_SERVICE_URL=http://stream-service:8004
STREAM_SERVICE_WEBHOOK_SECRET=<same value configured on stream-service>
```

`AI_RUNTIME_BASE_URL` có thể có hoặc không có suffix `/api/v1`; client Livento
chuẩn hóa về một prefix duy nhất. Kết nối WebSocket tự chuyển `http→ws` và
`https→wss`.

### stream-service

```dotenv
STREAM_SERVICE_WEBHOOK_SECRET=<shared internal secret>
LIVEKIT_HOST=wss://<same-livekit-host-used-by-ai>
LIVEKIT_API_KEY=<server key>
LIVEKIT_API_SECRET=<server secret>
AI_CONNECTOR_INTERNAL_URL=http://ai-connector-service:8006
AI_CONNECTOR_INTERNAL_SECRET=<same value as AI_RUNTIME_MEDIA_SECRET>
AI_CONNECTOR_INTERNAL_TIMEOUT=5s
```

### Production policy

- Production phải có `AI_RUNTIME_BASE_URL`; không dùng dummy runtime.
- Viewer token và admin token phải khác nhau, rotate độc lập.
- AI Runtime `/health/ready` phải trả HTTP 503 khi chưa sẵn sàng; không chấp nhận
  HTTP 200 kèm body `ok=false`. `ai-connector-service /readyz` phải tiếp tục
  fail closed khi runtime upstream chưa ready.
- HTTP readiness chỉ là điều kiện cần. Release bật Director phải có canary gửi
  một platform event hợp lệ, quan sát được speech lifecycle hoàn tất và xác nhận
  không có lỗi nền lặp lại. Không phát hành chỉ dựa trên `/health/ready=200`.
- Operator và internal media route không được đưa qua public gateway. Hai route
  dùng secret riêng để stream-service không có quyền swap LLM/TTS.
- AI Runtime production dùng Redis TLS, Postgres TLS và shared logical quota cho
  nhiều replica; authenticated identity được ưu tiên hơn IP. Đây là trách nhiệm
  deployment của AI Runtime và phải có evidence từ release của runtime.
- Provider/BYOK phải compose remote client thật; capacity self-host không dùng
  bằng 0. Không bật self-host Avatar khi runtime chỉ có stub.
- AI TTS production dùng `TTS_VOICE_STORE_URI` bền vững, không dùng `file://`.
  Nếu `LIVEAVATAR_TTS_BASE_URL` trỏ thẳng vào AI TTS service thì secret
  `LIVEAVATAR_TTS_API_KEY` của Livento phải khớp `TTS_AUTH_TOKEN` của AI TTS.
- VieNeu dùng SDK/provider model source mặc định; không thêm `WEIGHTS_S3_URI`,
  AWS CLI hoặc offline bootstrap cho engine hiện tại.
- Studio dùng `catalog/prepare`; backend tự đọc approved tenant product truth.
- `attach` và `plan/create` yêu cầu owner/admin và chỉ dành cho trusted advanced
  workflow. UI mặc định không cho nhập raw product payload.
- `AI_RUNTIME_SESSION_SANDBOX=false`.
- `BUDGET_FAIL_OPEN=false`.
- Giữ moderation và approved product claim pipeline bật.

## Thứ tự khởi động

1. PostgreSQL/Redis/Kafka/LiveKit.
2. Apply migration Livento.
3. AI runtime và readiness của nó.
4. Livento stream-service.
5. Livento ai-connector-service.
6. realtime-gateway, platform connector và API gateway.

`ai-connector-service /readyz` chỉ trả 200 khi cả PostgreSQL và AI readiness đều
thành công.

## Director release canary

Chạy canary trong deployment cô lập bằng đúng engine/provider sẽ dùng ở môi
trường đích. Không chạy canary này trực tiếp trên repository nguồn AI và không
dùng dữ liệu hoặc credential production.

1. Start một runtime session, attach ít nhất một sản phẩm và tạo plan.
2. Mở control WebSocket, sau đó gửi một comment/event có `event_id` ổn định qua
   endpoint `/events`.
3. Xác nhận event được nhận đúng một lần và speech lifecycle đạt trạng thái kết
   thúc; một HTTP 200 từ `/events` không đủ để kết luận Director hoạt động.
4. Stop session, chờ toàn bộ task nền kết thúc và xác nhận không còn task giữ
   session context.
5. Fail release nếu log có một trong các dấu hiệu sau, kể cả readiness vẫn 200:

```text
speech pipeline failed
NoneType' object has no attribute 'stream_audio
Task exception was never retrieved
KeyError
```

Canary phải có timeout và giới hạn số lần thử. Một lỗi speech lặp không giới hạn
là blocker vì có thể gây log storm, tăng chi phí quan sát và che khuất lỗi thật.
Bằng chứng baseline ngày 2026-08-28 nằm tại
`docs/architecture/ai-runtime-read-only-audit-2026-08-28.json`.

## Smoke test

### 1. Tạo avatar mapping

```http
POST /api/v1/workspaces/{tenantID}/ai-runtime/avatars/
Authorization: Bearer <Livento JWT>
Content-Type: application/json

{
  "ai_host_id": "<Livento AI host UUID>",
  "ai_host_config_id": "<approved config UUID>",
  "scope": "half",
  "ref_photo_url": "https://private-cdn.example/avatar.jpg",
  "voice": "vi_female_01"
}
```

Không dùng upstream avatar ID trong app; dùng `data.id` do Livento trả về.

### 2. Prepare một stream

Dùng stream lifecycle API hiện có. Event
`stream.session.prepare_requested` sẽ tự:

1. resolve avatar ready cho toàn bộ 1–4 cast member;
2. kiểm tra budget theo tổng provider-seconds trước khi tạo side effect;
3. start một provider session thật cho từng member; lỗi giữa chừng sẽ tự stop
   toàn bộ member đã start;
4. attach catalog snapshot vào primary Director session;
5. create run plan;
6. mark stream `ready`.

Kiểm tra:

```http
GET /api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/
Authorization: Bearer <Livento JWT>
```

### 3. Kiểm tra tương tác

Mint đội hình media thật:

```http
POST /api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/media/sources
Authorization: Bearer <Livento JWT>
```

Response phải có đúng số source bằng cast, position duy nhất từ 0 và đúng một
`primary`. Header phải là `Cache-Control: private, no-store`; không ghi token
vào log, database, local storage hoặc telemetry.

```http
POST /api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/say
Authorization: Bearer <Livento JWT>
Content-Type: application/json

{"text":"Xin chào, chào mừng mọi người đến với Livento!"}
```

Chat thật từ TikTok nên đi qua platform connector/Kafka để giữ
normalization/idempotency/moderation. Endpoint chuẩn là `/events`; `/chat` chỉ là facade tương thích có kiểm soát
cho operator/test, không phải đường tắt để frontend nhét platform credential.

### 4. RTMP/TikTok

1. Xác nhận TikTok RTMP readiness theo
   `docs/runbooks/tiktok-livestream-integration.md`.
2. Lấy official RTMPS URL/stream key từ workflow đã được TikTok phê duyệt.
3. Tạo broadcast destination mã hóa trong platform connector, rồi gọi LiveKit
   egress bằng `destination_ids`. Stream service resolve primary room, mint
   cohost token qua private internal route và chỉ cho renderer bắt đầu khi đủ
   video track:

```http
POST /api/v1/workspaces/{tenantID}/streams/{streamSessionID}/livekit/egress
Authorization: Bearer <Livento JWT>
Content-Type: application/json

{
  "destination_ids": ["<active broadcast destination UUID>"],
  "layout": "speaker"
}
```

TikTok OAuth thành công không đồng nghĩa có quyền LIVE/RTMP. Không bật cờ RTMP
cho tới khi account/workflow thật đã được chấp thuận.

## Quan sát

- `GET ai-connector-service:8006/healthz`: process sống.
- `GET ai-connector-service:8006/readyz`: DB + upstream AI sẵn sàng.
- Public workspace health: `GET .../ai-runtime/health` và `/ready`.
- Kafka:
  - input lifecycle: các topic `stream.session.*`;
  - chat đã duyệt: topic cấu hình bởi `AI_CHAT_CONSUMER_TOPICS` (mặc định `livestream.chat.message.approved`);
  - output runtime event: `ai.runtime.control.event`.
- Log correlation chính: `tenant_id`, `stream_session_id`, `runtime_session_id`.
  Không log bearer token, WebSocket URL có token, LiveKit token hoặc RTMP key.

## Xử lý sự cố

| Triệu chứng | Kiểm tra | Hành động |
|---|---|---|
| `/readyz` 503 | AI `/health/ready`, network/DNS, viewer config | Khôi phục runtime; không bypass readiness production |
| `/readyz` 200 nhưng Director không nói | Speech lifecycle, `stream_audio`, engine composition và log canary | Chặn release; sửa hoặc nâng phiên bản AI Runtime rồi khóa lại commit/hash phía Livento |
| Log `speech pipeline failed` lặp liên tục | Director retry loop, render backend và TTS composition | Dừng phiên/canary để giới hạn log storm; không coi HTTP 200 là phục hồi |
| Stop xong có `Task exception was never retrieved` hoặc `KeyError` | Playback task còn chạy sau khi session context bị xóa | Chặn release; yêu cầu AI Runtime hủy/join task nền trước khi xóa session |
| Start trả 409 pending | Session đang `starting/stopping` | Chờ lifecycle event; không đổi idempotency key tùy tiện |
| Start trả idempotency conflict | Cùng key nhưng khác stream/payload | Sửa caller; dùng event ID ổn định cho cùng operation |
| Stream chuyển failed | `last_error`, attach/plan logs, product schema | Sửa runtime/catalog rồi tạo operation/stream mới theo policy |
| AI nói sai giá | Currency/amount, live override, approved claim | Chỉ VND integer được gửi; sửa product truth, không sửa prompt để che dữ liệu sai |
| Egress không có video AI | Mapping `ai_runtime_sessions`, AI LiveKit host | Xác nhận room name là runtime session ID và cùng LiveKit deployment |
| Multi-KOL chỉ có host chính | Cast/avatar mapping, `/media/sources`, internal media secret | Mọi member phải có avatar ready; xác nhận source count bằng cast và stream-service gọi được private ai-connector |
| Renderer không `START_RECORDING` | Số remote video track, cohost token TTL, LiveKit network | Khôi phục member bị thiếu; không bypass readiness hoặc fallback sang poster |
| Không có realtime event | event bridge flag, Kafka, WS auth | Kiểm tra server-side bridge và topic; không đưa token WS ra frontend |
| Avatar mất sau restart AI | AI avatar store/persistence | Tạo lại mapping/avatar theo runbook; triển khai provider persistence trước production |
| Generation job cũ 404 | Upstream không có `/v1/generation/jobs` | Không dùng legacy generation path cho realtime; cần contract upstream riêng |

## Rollback an toàn

1. Dừng nhận stream mới.
2. Dừng/ending các stream đang active để connector gửi stop tới AI.
3. Tắt `AI_RUNTIME_LIFECYCLE_CONSUMER_ENABLED` và event bridge.
4. Roll back Livento deployment.
5. Chỉ chạy migration down khi không còn code nào đọc mapping.

Không xóa hoặc chỉnh sửa source/data của AI runtime trong quy trình rollback này.

## P0 rescue commands (P0-FB-016)

`LIVENTO_P0_RESCUE_COMMANDS` (default off) is read only when a session **starts**: by
ai-connector-service (which decides) and by the AI Runtime (which must agree). The
per-session rescue marker is the single gate afterwards. ai-connector sets it only for a
Facebook P0 session with the switch on, sends `rescue_commands` to the Runtime and stores
`execution_rescue` in the runtime session metadata. Runtime stores `p0_rescue` only if its
own switch is also on. Everything downstream reads the marker, never the live switch:
Runtime capabilities (`GET .../execution` advertises `command.*` per session), the Runtime
command endpoint and legacy-interrupt guard, the API command endpoint and legacy
interrupt/stop guard, stream-service (business pause, emergency stop) and Web.
Unmarked sessions (TikTok, legacy, started while off) never see any new behavior, and
flipping the switch does not change a running session.

Partial deployment is "both or neither": the Runtime start response echoes
`rescue_commands` (whether it accepted the marker) and the API sets `execution_rescue`
from that echo. API on / Runtime off therefore yields an unmarked session that stays fully
legacy (interrupt, stop, emergency-stop work); API off / Runtime on never marks.

Required configuration with the switch on: Runtime `ADMIN_API_TOKEN` (the Runtime refuses to
boot without it, in every APP_ENV) and the same value as the API `AI_RUNTIME_ADMIN_TOKEN`
(ai-connector exits at startup without it; the client never asks the Runtime to mark
without it). The API's internal lifecycle Stop sends it in `X-Livento-Internal-Cleanup`;
the Runtime accepts that header on a marked session's legacy `/stop` only when it equals a
non-empty admin token.

When marked: legacy interrupt and in-flight stop return `USE_EXECUTION_COMMAND`; business
pause is rejected; the business `/emergency-stop`, `/stop`, `/complete` and `/fail` are
refused with `use_execution_command` for a live or paused stream (use `end` or
`emergency_end`) and only act on a pre-live stream. The refusal holds only while the execution is alive. It is lifted
(the owner routes work, with `scheduled_end_at` null or not) when server-held evidence
says the execution is dead: the `ai_runtime_sessions` row is `stopped` or `failed`; the
Runtime reported phase `failed` or `ended` for the current generation
(`execution_terminal_phase` + `execution_terminal_generation`); or stored unreachable
evidence (`execution_unreachable_since` + `_generation`, written by ai-connector from its own
Runtime reads) is at least `STREAM_EXECUTION_UNREACHABLE_GRACE` old (default 2m, compared with
stream-service's own clock only; future, unparseable, other-generation or generation-less
evidence is ignored). Stored unreachable evidence is never trusted alone. Final rule:
- Evidence: ai-connector records `execution_unreachable_since` from a Runtime read the caller did
  not cancel when the Runtime gave no response within the read timeout (hung or black-holed host),
  refused or reset the connection, answered 404 (session gone), or a proxy/load balancer answered
  502 or 504 (gateway could not reach the Runtime). A 503 (a healthy Runtime that is not ready
  answers it) and every other HTTP answer are `unknown` and record nothing. Behind a proxy, the
  Runtime's gateway-failure codes (502/504) are what make a dead Runtime detectable; a proxy that
  turns outages into 503 keeps the owner routes closed until the scheduler's overdue stop.
- First owner end attempt on a marked live stream with no evidence: one end-time probe records it and
  the route stays 409 `use_execution_command`.
- A later attempt, once the evidence is at least `STREAM_EXECUTION_UNREACHABLE_GRACE` (2m) old, triggers
  a fresh probe (`POST /internal/v1/ai-runtime/sessions/{tenant}/{stream}/execution-probe`, shared
  internal secret, detached Runtime read, so the owner request cannot fake or suppress it); only a probe
  answer of `unreachable` (or a terminal phase) opens the route. Alive, unknown, a failed probe or no
  prober configured keep it closed.
- Timeouts: `AI_RUNTIME_PROBE_TIMEOUT` 8s (ai-connector probe read) < `STREAM_EXECUTION_PROBE_TIMEOUT` 12s
  (stream-service wait; its HTTP client allows +2s) < `STREAM_EXECUTION_UNREACHABLE_GRACE` 2m. With the
  rescue switch on, ai-connector and stream-service exit at startup with an ERROR if this order is
  violated. While the Runtime is alive an owner end attempt on a marked live stream costs one probe
  (up to 12s) before the 409.
The probe route and media-sources share the internal media secret (`AI_CONNECTOR_INTERNAL_SECRET`,
development fallback outside production): use a strong secret in production and never expose
`/internal/v1/ai-runtime` publicly. A read the caller cancelled or timed out records nothing. Any good read clears the
evidence. A Runtime-reported failed phase is reported to stream-service
`/internal/ai/runtime-failed` (record-then-notify: retried on later reads until acknowledged),
which fails the marked live stream through the system path. No evidence means alive.
Emergency stop on a dead execution takes the legacy FAILED path.
System-originated ends are not
refused: the scheduler's overdue stop (`scheduled_end_reached`), Runtime-evidence ends,
and lifecycle/entitlement consumers. Runtime `PUT /sessions/{id}/script-set` (authoring
rebind, viewer auth, also reachable via the operator proxy) still interrupts playback on a
marked session without an audited command: a documented P0-FB-018/019 dependency.
The facade `/stop` is refused when the phase is unreadable only for a live or paused
stream; orphaned or pre-live ones can still be cleaned up. Enable order: API
(migration 000045 first) -> Runtime -> Web -> flip the switch on both backends, then
start new sessions. End ends the session immediately with no spoken closing (approved
closing is deferred; C-RESCUE-CMD-001 amendment recorded by Main Management). Rollback:
unset the switch; new sessions start unmarked.

End recovery: the Runtime completes a lost `closing -> ending` on the next execution
read; the API reconciles a lost End watcher on the next `GetExecution`. There is no
API startup scan for pending Ends: that is a P0-FB-019 dependency (durable terminal
reconciliation).

## P0 direct-input closure (P0-FB-015, API half)

Viewer-origin text reaches a P0 session only through platform adapter -> durable inbox ->
automated moderation -> approved topic -> delivery. A **P0 session** is a runtime mapping
whose server-owned metadata has `execution_contract == "p0.execution.v1"` (the 003/016
selector; client metadata and request-supplied `p0.v1` markers never select it).

Disabled for P0 sessions (default decision D1, FLAG-015-1 pending Product), each returning
**409 `DIRECT_INPUT_DISABLED`** before any Runtime, LLM, TTS or transport call and writing a
structured audit log line (`audit_event=direct_input_rejected`, `reason`, `route`, `actor_id`,
`tenant_id`, `stream_session_id`):

| Facade | Routes |
|---|---|
| `/workspaces/{tenantID}/ai-runtime/sessions/{sessionID}/` | `events`, `chat`, `ingest`, `say` (plain and `generate=true`), `attach`, `plan/create` |
| `/workspaces/{tenantID}/live-avatar/sessions/{sessionID}/` | `speak`, `chat` |

Legacy sessions are unchanged. A mapping lookup failure fails closed (no Runtime call). Chat and
ingest never answer `202 Accepted:false` for a P0 session. `config` and `script-set` are not
input routes and are unchanged (`script-set` is the approved 004/005 binding path).
The audit is a structured log line; there is no durable audit table in ai-connector yet.

Operator proxy (`/api/v1/operations/ai-runtime`): every session-scoped mutation
(`/sessions/{id}/...` except GET, and `/media/livekit/room/{id}`) is removed from the catalog
like `/execution` (35 operations; the filter is in `runtimeops/catalog.go`, so the reviewed
upstream snapshot and its provenance hash are untouched). Such an operation id now answers
400 `UNKNOWN_OPERATION` with no upstream call. `POST /sessions` (start) and authoring operations
remain. The admin `POST /engines/tts/preview` stays: it needs the admin token, returns a WAV
only in the HTTP response to the calling browser, and in Runtime `voices.py` it neither takes a
session id nor touches a room, egress or session speech evidence. It shares the loaded TTS
engine with live speech (capacity only, not a content path).

Live-avatar transport (B1): only `speak` and `chat` push audio (`transport.Speak`); both are
gated. `media` returns the live-avatar provider's own viewer token, not the P0 session media.
The C-MEDIA-001 proof that the live-avatar room can never be the P0 selected media belongs to
P0-FB-010.

Raw topic (F1): `AI_CHAT_CONSUMER_TOPICS` containing `livestream.chat.message.received` (or the
`chat.message.received` alias) now fails startup in every environment unless a non-production
run sets `AI_CHAT_CONSUMER_ALLOW_RAW_TOPIC=true`; production never accepts it. Raw events are
also skipped per event as `unsupported_event_type`. The stream-service chat simulator publishes
only to its SSE broker (`NO_AI_PATH`, test-enforced).

### Manual chat approval (moderation-service, migration 000048)

`PATCH .../moderation/queue/{id}` with `status=approved` on a `chat_message` item is rejected
(400 `CHAT_APPROVAL_REQUIRES_DECISION`). `POST .../decision` `approve` is the only approval path.
For items the chat gate sent to review, the gate stores the canonical approved-event payload in
`moderation_chat_approvals` (same transaction as the item). Approving then, in one transaction,
records the decision plus either a `pending` publication or an audited `approved_not_delivered`
queue event with reason `hard_expired`, `session_not_live`, `binding_inactive`,
`missing_original_time` (no original source time), `item_deleted` (the item was soft-deleted
before the relay published; deleting resolves a pending row in the same transaction and the relay
re-checks at claim time) or `no_canonical_message` (no ledger row, so a
reviewer-created or pre-ledger item can never publish). The relay (inside the chat gate process)
claims pending rows with `FOR UPDATE SKIP LOCKED` leases, re-checks eligibility, publishes to
`livestream.chat.message.approved` with `approvedEventID(item)` (tenant + idempotency key, the
same identity as the automatic path, so the 013 `ai_requests` dedup collapses duplicates), then
marks the row `published`. A crash before publish is retried after the lease; a crash after
publish republishes the same identity. "Approved" on the queue item never implies delivery: read
the ledger status. No-human automatic allow/block/review is unchanged and REVIEW items nobody
approves never speak.

Hard expiry is measured from the ORIGINAL comment time, never reset by approval time, and uses
the absolute difference like the Runtime. The window `MODERATION_CHAT_APPROVAL_HARD_EXPIRY`
defaults to **24h**, the Runtime ingestion rule: `backend_service/application/platform_events/models.py`
`MAX_STALENESS_SEC = 24 * 60 * 60`, enforced in `ingestion.py` `_reject_reason` as reason
`occurred_at_out_of_range` (Runtime main 7c39c23). An approval older than that is recorded
`approved_not_delivered(hard_expired)` instead of publishing an event the Runtime would reject.
This is the only hard-expiry rejection the Runtime has. The Director selection window (75s,
`director/config.py` `selection_window_sec`) is a later Q&A horizon that does not reject the
event: a manually approved comment older than 75s can still be accepted by the Runtime and then
not selected; that is Runtime evidence (013), not an API outcome. If the Runtime constant changes,
change the default and the pinned test `TestDefaultHardExpiryMatchesRuntimeIngestionRule`.
The relay and the decision refuse `MODERATION_CHAT_APPROVAL_HARD_EXPIRY` minus
`MODERATION_CHAT_APPROVAL_EXPIRY_MARGIN` (default **5m**, so 23h55m) as `hard_expired`, so a
near-boundary approval is not published only to be rejected by the Runtime after relay latency or
clock skew. A negative margin disables it; a margin not smaller than the hard expiry is ignored.
`session_not_live` counts only status `live`: a paused stream is NOT live, so approvals are
recorded `session_not_live` while paused. The relay runs only while `MODERATION_CHAT_GATE_ENABLED`
is true; with the gate off, moderation-service logs a warning at startup if approvals are still
pending. `MODERATION_CHAT_APPROVAL_RELAY_INTERVAL` (default 2s) sets the poll.

Migration 000048 down refuses to run while ledger or `approved_not_delivered` rows exist; archive
and delete them deliberately first. Disposable PostgreSQL tests:
`LIVENTO_MODERATION_TEST_DATABASE_URL=postgres://...@127.0.0.1:<port>/livento_moderation_test
go test -p 1 ./cmd/moderation-service/internal/repository/`. They skip when unset, like the other
repository suites, and are not run by CI without a database.
