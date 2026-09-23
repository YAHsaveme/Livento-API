# LIVENTO Multi-Platform Integration Hub

Hướng dẫn thao tác dành cho chủ tài khoản, kèm đường link từng portal: [social-platform-onboarding.vi.md](../social-platform-onboarding.vi.md).

Trạng thái adapter hiện tại: TikTok Login Kit, YouTube OAuth, Facebook Page OAuth, Twitch OAuth và TikTok Shop seller authorization đã có luồng backend; các API LIVE cần review/partner approval vẫn fail-closed và sử dụng Destination Vault khi nền tảng cấp RTMP chính thức.

## 1. Mục tiêu và nguyên tắc

Livento là control plane đa tenant cho KOL AI Livestream. Mọi nền tảng được chuẩn hóa về cùng một mô hình phiên, chat, moderation, analytics và egress trước khi dữ liệu cần thiết được chuyển đến AI runtime.

Các bất biến production:

- Frontend chỉ gọi Livento API Gateway, không gọi AI runtime hoặc API nền tảng trực tiếp.
- Access token, refresh token và stream key không được trả về frontend, log, analytics hoặc canonical event.
- Livento không công bố một capability là hoạt động chỉ vì đã có client ID/secret.
- Capability cần App Review/partner approval phải fail-closed đến khi được phê duyệt thật.
- Event simulator tắt mặc định trong production; webhook thật phải có chữ ký, replay protection và idempotency.
- Mọi mutation quan trọng yêu cầu role `owner` hoặc `admin`.

## 2. Trạng thái triển khai thật

| Nền tảng | API/cơ chế chính thức | Adapter trong build hiện tại | Đường phát an toàn |
|---|---|---|---|
| TikTok | Login Kit, Content Posting; quyền LIVE phụ thuộc TikTok/creator | OAuth TikTok đã triển khai | RTMP/RTMPS chính thức lưu trong Destination Vault sau khi được cấp quyền |
| YouTube | Live Streaming API: broadcast/stream/chat | OAuth và live-control adapter đang `implementation_pending` | Destination Vault dùng ingest URL/key chính thức; API control chỉ bật sau Google verification |
| Facebook | Meta App Review và quyền Live Video tương ứng | Page OAuth và polling comments đã có; LiveVideo create/end còn `implementation_pending`; webhook mới lưu receipt | Destination Vault sau App Review/quyền tài khoản, RTMPS và exact LiveVideo binding; xem [kế hoạch Facebook](../architecture/facebook-platform-integration-plan.vi.md) |
| Instagram | Meta App Review hoặc Live Producer theo tài khoản | Adapter đang `implementation_pending` | Destination Vault khi tài khoản đủ điều kiện |
| Twitch | Helix, EventSub, chat, RTMP | Adapter đang `implementation_pending` | Destination Vault; không giả lập EventSub/OAuth |
| Shopee/Lazada | Partner API theo thị trường/hợp đồng | `requires_partner_approval` | Chỉ bật sau partner approval và credentials thật |
| LinkedIn/X/Kick | Quyền LIVE/API phụ thuộc ứng dụng/tài khoản | `implementation_pending` hoặc `requires_partner_approval` | Destination Vault hoặc adapter chính thức sau approval |
| Zalo | OA API; không giả định public LIVE ingest | Adapter đang `implementation_pending` | Dùng OA/webhook và liên kết luồng ngoài khi phù hợp |
| Custom | Hợp đồng Livento + signed webhook | Có canonical router | Destination Vault với DNS allowlist production |

Nguồn capability:

- [YouTube Live Streaming API](https://developers.google.com/youtube/v3/live/getting-started)
- [YouTube Live API reference](https://developers.google.com/youtube/v3/live/docs)
- [TikTok for Developers](https://developers.tiktok.com/doc/)
- [TikTok Login Kit for Web](https://developers.tiktok.com/doc/login-kit-web)
- [Meta Live Video API](https://developers.facebook.com/docs/live-video-api/)
- [Twitch API](https://dev.twitch.tv/docs/api/)
- [LinkedIn Live Video API](https://learn.microsoft.com/linkedin/marketing/community-management/shares/live-video-api/)

## 3. Catalog và readiness

API:

- `GET /api/v1/workspaces/{tenantID}/platforms/catalog`
- `GET /api/v1/workspaces/{tenantID}/platforms/{platform}/integration-readiness`

Các state:

- `connected`: có connection active.
- `ready_to_connect`: credential, approval và adapter thật đều sẵn sàng.
- `missing_credentials`: thiếu secret/config bắt buộc.
- `requires_partner_approval`: thiếu App Review/partner scope/quyền LIVE.
- `manual_setup`: cần ingest URL/stream key chính thức.
- `implementation_pending`: có thể đã có credential nhưng adapter chưa tồn tại trong build; production bị khóa.

Hai cờ phải được UI tôn trọng:

- `oauth_adapter_available`
- `live_control_available`

Không dùng `configured=true` để suy ra rằng OAuth hoặc LIVE control đã hoạt động.

## 4. Broadcast Destination Vault

### Public API

- `GET /api/v1/workspaces/{tenantID}/platforms/broadcast-destinations`
- `POST /api/v1/workspaces/{tenantID}/platforms/broadcast-destinations`
- `DELETE /api/v1/workspaces/{tenantID}/platforms/broadcast-destinations/{destinationID}`

Request tạo:

```json
{
  "platform": "youtube",
  "name": "Kênh chính",
  "stream_url": "rtmps://a.rtmp.youtube.com/live2",
  "stream_key": "<one-time secret>"
}
```

Response chỉ chứa:

```json
{
  "id": "<uuid>",
  "platform": "youtube",
  "name": "Kênh chính",
  "status": "active",
  "redacted_url": "rtmps://a.rtmp.youtube.com/…"
}
```

### Bảo mật

- AES-256-GCM, random nonce cho mỗi lần ghi.
- AAD ràng buộc `tenant_id | platform | destination_id | broadcast-destination`.
- Key material chỉ nằm trong secret manager.
- Chặn `localhost`, `.local`, IP literal và scheme ngoài `rtmp`/`rtmps`.
- Production bắt buộc `BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES`.
- Tối đa 8 destination cho một lần resolve.
- API public không có endpoint đọc plaintext.
- Resolve chỉ qua `POST /internal/v1/broadcast-destinations/resolve` với service secret.

### Egress

Studio gửi `destination_ids`, không gửi raw RTMP URL:

```json
{
  "destination_ids": ["<uuid-1>", "<uuid-2>"],
  "layout": "speaker"
}
```

`stream-service` resolve qua mạng nội bộ rồi chuyển URL cho LiveKit. Mọi URL trong response egress, error hoặc manifest đều được redaction trước khi về browser.

Trong production:

```env
LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED=false
```

## 5. Mã hóa OAuth credential

Migration `000021_platform_credential_encryption` thêm ciphertext và key ID cho `platform_connections`. Tất cả write mới:

- ghi `access_token_ciphertext`, `refresh_token_ciphertext`;
- đặt cột plaintext cũ về `NULL`;
- ràng buộc ciphertext bằng AAD tenant/platform/account/token-kind.

Cấu hình:

```env
PLATFORM_TOKEN_ENCRYPTION_KEY_ID=v1
PLATFORM_TOKEN_ENCRYPTION_KEY=<base64-encoded 32 bytes>
PLATFORM_TOKEN_ENCRYPTION_PREVIOUS_KEYS=
```

Sinh key bằng PowerShell:

```powershell
[Convert]::ToBase64String([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
```

Không sao chép key vào ticket, log, source code hoặc Vercel frontend variables.

## 6. Quy trình rotation không downtime

1. Giữ key hiện tại dưới dạng decrypt-only:

   ```env
   PLATFORM_TOKEN_ENCRYPTION_PREVIOUS_KEYS=v1:<old-base64-key>
   ```

2. Cấp key mới:

   ```env
   PLATFORM_TOKEN_ENCRYPTION_KEY_ID=v2
   PLATFORM_TOKEN_ENCRYPTION_KEY=<new-base64-key>
   ```

3. Redeploy `platform-connector-service`.
4. Refresh/reconnect từng connection để ciphertext được ghi bằng `v2`.
5. Kiểm tra không còn row dùng `v1`.
6. Gỡ `v1` khỏi previous keys và redeploy.

Không gỡ key cũ trước khi toàn bộ ciphertext đã được re-encrypt.

## 7. Rollout migration

1. Backup database và xác nhận `set_updated_at()` đã tồn tại.
2. Chạy `000020`, `000021`, `000022` theo đúng thứ tự.
3. Cấp các secret production trước khi mở OAuth/destination create.
4. Deploy platform connector trước, stream service sau.
5. Reconnect connection cũ để chuyển dần plaintext sang ciphertext.
6. Theo dõi index:

   ```sql
   SELECT count(*)
   FROM platform_connections
   WHERE access_token IS NOT NULL OR refresh_token IS NOT NULL;
   ```

7. Chỉ xóa đường đọc legacy trong một migration tương lai khi kết quả bằng `0`.

## 8. Cấu hình production bắt buộc

```env
APP_ENV=production
PLATFORM_EVENT_SIMULATOR_ENABLED=false
LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED=false
PLATFORM_TOKEN_ENCRYPTION_KEY_ID=v1
PLATFORM_TOKEN_ENCRYPTION_KEY=<secret>
PLATFORM_CONNECTOR_INTERNAL_URL=http://platform-connector-service:8005
PLATFORM_CONNECTOR_INTERNAL_TIMEOUT=5s
PLATFORM_CONNECTOR_INTERNAL_SECRET=<random-secret>
BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES=<approved-provider-hosts>
```

Provider secrets, webhook secrets và approval flags nằm trong `.env.example`.

## 9. Checklist onboarding một nền tảng

1. Tạo developer app bằng tài khoản doanh nghiệp do Livento quản lý.
2. Khai báo callback HTTPS chính xác, không dùng wildcard.
3. Xin scope tối thiểu và hoàn tất App Review/verification.
4. Lưu secret trong secret manager; không dùng biến `VITE_*`.
5. Triển khai adapter thật và contract tests.
6. Kết nối sandbox/test account.
7. Xác minh refresh/revoke/token expiry.
8. Cấu hình webhook chữ ký, timestamp, replay và dedupe.
9. Thêm DNS ingest chính thức vào RTMP allowlist.
10. Chạy private/unlisted live và quan sát chat, moderation, viewer metrics, latency, cost.
11. Chỉ khi tất cả đạt mới chuyển state sang `ready_to_connect`/`connected`.

## 10. Incident và rollback

- Tắt approval/RTMP flag để readiness fail-closed.
- Disable destination bị nghi ngờ và stop egress.
- Revoke token tại provider rồi disconnect connection.
- Rotate provider secret, webhook secret hoặc encryption key tùy phạm vi.
- Không replay commerce event nếu idempotency chưa được xác nhận.
- Không dùng migration down cho `000021`/`000022` khi vẫn còn ciphertext cần giải mã.
