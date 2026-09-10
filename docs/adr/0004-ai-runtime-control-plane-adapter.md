# ADR 0004: Livento làm control plane cho AI livestream runtime

- Trạng thái: Chấp nhận
- Ngày: 2026-07-23
- Phạm vi: Livento ↔ `ai-livestream-commerce-vn`

## Bối cảnh

AI runtime hiện cung cấp FastAPI cho session, director chat/ingest, catalog,
run plan, avatar, LiveKit media và engine administration. Runtime không có
tenant trong public schema, avatar store mang phạm vi toàn cục, và credential
viewer/admin là credential cấp dịch vụ.

Livento là SaaS đa tenant dành cho nhà bán lẻ/doanh nghiệp. Hệ thống đã sở hữu
workspace RBAC, AI host/config, product truth, moderation, budget, stream
lifecycle, platform credential, LiveKit egress và TikTok integration.

## Quyết định

Thêm adapter/control plane trong `ai-connector-service`:

1. Public API của Livento dùng JWT + workspace scope và không proxy ID/secret
   tùy ý.
2. Hai bảng Livento-owned ánh xạ tenant/stream/avatar sang opaque runtime ID.
3. Start session bắt buộc idempotency key, request hash và transition nguyên tử.
4. Stream lifecycle được kết nối bằng Kafka và internal callback có shared
   secret.
5. Catalog được snapshot từ nguồn Livento, chỉ gồm claim đã duyệt; price chỉ
   được truyền theo contract VND của runtime.
6. Provider WebSocket nằm server-side và được bridge sang canonical Kafka event.
7. LiveKit egress resolve room name từ mapping AI session, cho phép room do AI
   tạo được đẩy tới RTMP/TikTok.
8. Engine/admin API chỉ tồn tại trên internal route với secret riêng.

## Các lựa chọn không dùng

- Frontend gọi thẳng AI: làm lộ service token, mất tenant isolation/audit và
  buộc app phụ thuộc provider schema.
- Chia sẻ database giữa hai dự án: tạo coupling schema, phá ownership và làm
  rollback độc lập khó khăn.
- Sửa source AI để thêm tenant: ngoài phạm vi yêu cầu và làm Livento phụ thuộc
  một fork.
- Dùng `WS /ws/platform` trực tiếp: bỏ qua normalization, idempotency,
  moderation và budget pipeline hiện có.

## Hệ quả

- Có thêm state mapping và lifecycle consumer cần migration/monitoring.
- AI runtime có thể được nâng cấp độc lập nếu adapter contract test còn pass.
- Provider session đã tạo nhưng DB completion thất bại sẽ được stop theo
  compensation; nếu compensation cũng lỗi phải cảnh báo orphan session.
- Avatar durability vẫn bị giới hạn bởi store của runtime cho tới khi provider
  có persistence production.
- Legacy generation job không được giải quyết bởi realtime API hiện tại.

## Rollback

Tắt `AI_RUNTIME_LIFECYCLE_CONSUMER_ENABLED` và
`AI_RUNTIME_EVENT_BRIDGE_ENABLED`, dừng
ai-connector mới, rồi chạy migration down `000020`. Không xóa/sửa dữ liệu hay
source trong dự án AI.
