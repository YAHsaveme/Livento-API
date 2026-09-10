# ADR 0005: LiveAvatar LITE là renderer do Livento điều phối

- Status: Accepted
- Date: 2026-07-26

## Context

Livento cần xem và điều khiển avatar realtime trong Professional Studio, đồng
thời dùng LLM/TTS riêng và giữ nguyên dự án AI hiện có. LiveAvatar FULL sở hữu
nhiều phần của conversational stack, trong khi LITE cho phép Livento sở hữu
toàn bộ LLM/TTS/orchestration.

## Decision

1. Dùng LiveAvatar `LITE`.
2. `ai-connector-service` là facade duy nhất tới LiveAvatar, LLM và TTS.
3. Dùng LiveAvatar Sandbox/managed LiveKit cho preview đầu tiên.
4. Tái sử dụng `livekit-client` hiện có trong Studio; không thêm SDK frontend
   hoặc provider secret vào browser.
5. Persist lifecycle tenant-safe, không persist transport credential.
6. Mọi command ghi trạng thái phải được backend kiểm tra JWT, WorkspaceContext
   và role owner/admin.
7. Production publishing vẫn qua Livento LiveKit/egress. Giai đoạn tiếp theo sẽ
   dùng BYO Livento LiveKit thay cho managed room để avatar trở thành participant
   trong room phát đa nền tảng.

## Consequences

- LLM/TTS có thể đổi mà không thay đổi renderer.
- Secret và tenant boundary nằm trong Livento.
- Managed LiveKit preview không tự động trở thành nguồn cho Livento egress.
- In-memory WebSocket transport cần session affinity hoặc single owner khi scale.
- Connector restart yêu cầu tạo lại LiveAvatar session vì credential ngắn hạn
  không được lưu DB.

## Rejected alternatives

- Gọi LiveAvatar trực tiếp từ React: làm lộ API key và bỏ qua tenant/RBAC.
- Lưu `ws_url`/LiveKit token vào PostgreSQL: tăng blast radius khi DB bị lộ.
- Thay AI Runtime hiện hữu bằng LiveAvatar: làm mất các năng lực commerce,
  moderation, orchestration đang có và đi ngược yêu cầu không sửa dự án AI.
