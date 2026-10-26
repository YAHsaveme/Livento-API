# Live follow v1 (API side)

Studio follows (a) the position of the host in the approved script and (b) the fate of each comment. The Runtime
produces the facts (`live-follow-events.md` in the Runtime repo, `schema_version` 1); the API only relays and guards.

## Snapshot (recovery)

`GET /api/v1/workspaces/{tenantID}/ai-runtime/sessions/{streamSessionID}/live-follow`
(existing ai-runtime facade, so nginx already routes it; no new location). `streamSessionID` is the business stream
session id. Any workspace member (membership checked by `WorkspaceContext`); `Cache-Control: private, no-store`.

| Case | Result |
|---|---|
| Runtime switch on, session matches | 200, the Runtime JSON verbatim (unknown fields kept, <= 1 MiB) |
| Runtime switch off | 200 `{"schema_version":1,"enabled":false,"reason":"runtime_disabled"}` |
| No runtime session / Runtime 404 / no execution contract | 200 `enabled:false`, reason `not_attached` / `no_execution_contract` |
| Runtime answers another tenant / business session / runtime session / generation | 409 `LIVE_FOLLOW_SESSION_MISMATCH`, no body from the Runtime |
| Runtime error, timeout (4 s), invalid JSON, body over 1 MiB (including trailing whitespace) | 503 `LIVE_FOLLOW_UNAVAILABLE`, no upstream detail |

Web shows the feature only when `enabled` is true.

## Events (live)

The bridge already relays every Runtime control event as topic `ai.runtime.control.event`, event type
`ai.runtime.<runtime type>`, so the new facts arrive as `ai.runtime.live_follow.comment.cluster_assigned`,
`.cluster.turn_selected`, `.turn.completed|cancelled|failed`, `.comment.deferred|skipped`, `.position.updated`, with the
Runtime event under `payload.event` (all fields, including `source_event_id`, `stream_epoch`, `follow_sequence`,
`generation`). The gateway has no event-type allowlist and scopes by tenant + business session (envelope), so no change
there. New guard: the bridge drops a `live_follow.*` event whose own `tenant_id`, `business_session_id`,
`runtime_session_id` or `generation` is non-null and differs from the session the bridge serves.

Reconcile from the snapshot when `stream_epoch` changes, `follow_sequence` has a gap, or `dropped_events > 0`; apply
events with `follow_sequence > watermark`. Idempotency key: `source_event_id`.

## Joining a Runtime comment fact to a Studio chat item

Never by text or name. Studio chat items arrive on `livestream.chat.message.received` (raw envelope `event_id` =
inbox `RawEventID`). The Runtime `event_id` is the id of the *approved* event, which differs, so it cannot be joined to
the raw item. Join on `comment_key`, which the Runtime builds as
`platform/connected_account_id/external_session_id/source_message_id`, each part percent-encoded with
RFC 3986 unreserved characters kept (Python `urllib.parse.quote(part, safe="")`). From the raw chat payload:

| key part | chat payload field |
|---|---|
| platform | `platform` |
| connected_account_id | `platform_account_id` (also `metadata.platform_account_id`) |
| external_session_id | `metadata.external_session_id` |
| source_message_id | `platform_message_id` |

The API already requires these to equal the session binding before a comment reaches the Runtime
(`live_chat_input.go`), so a mismatching item is simply never labelled. JavaScript `encodeURIComponent` leaves
`!'()*` unescaped: encode those too. An item with a missing part, or no matching fact yet, is "Chua xac nhan".

## Giới hạn đã biết (MVP)

- Snapshot nằm trong RAM Runtime. Nếu Runtime restart giữa live, các kết cục đã biết trong Runtime bị mất;
  snapshot phục hồi không thể khôi phục chúng. Web giữ các kết cục final đã nhận trước đó, nhưng một Web client
  mới kết nối không thể lấy lại chúng từ snapshot sau restart. Chưa có báo cáo sau live.
- Comment bị moderation chặn hoặc không giao được trước khi tới Runtime hiện là **“Chưa xác nhận”**:
  snapshot và live-follow events chưa bao gồm các facts moderation/delivery này.
- Hướng nâng cấp: bảng projection bền vững, canonical identity thống nhất để nối comment với facts, và ledger
  moderation/delivery để lưu cả kết cục xảy ra trước Runtime. Các thay đổi đó cần thiết kế DB/migration riêng;
  MVP này không thêm bảng hay migration (schema giữ ở 88).
