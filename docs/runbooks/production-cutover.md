# LIVENTO Production Cutover Runbook

Ngày cập nhật: 2026-08-24

Runbook này là cổng phát hành bắt buộc cho backend LIVENTO, Vercel frontend,
TikTok Login Kit và Destination Vault. Không lưu secret thật trong tài liệu,
Git, ảnh chụp, video review hoặc Vercel frontend environment.

## 1. Trạng thái đã xác minh

- Frontend production hiện tại: `https://livento.vercel.app`.
- Custom domain do Cloudflare quản lý: `livento.me`.
- Chứng chỉ ACM `api.livento.me` đã được cấp tại `ap-northeast-2`.
- `api.livento.me` chưa có DNS record.
- AWS chưa có ECS/EKS, RDS, ALB, SSM parameters hoặc backend runtime.
- AWS CLI hiện đăng nhập bằng account root; không được dùng identity này để
  provision, ghi secret hoặc migrate production.
- Vercel CLI có token cũ không hợp lệ; owner phải đăng nhập lại.

## 2. Quyết định cần chủ tài khoản xác nhận

Kiến trúc MVP đã chọn trong ADR 0003 dùng ECS trên EC2 Spot ARM64, một data node
On-Demand, RDS PostgreSQL Single-AZ và ALB. Ngân sách ước tính trong runbook hiện
tại là khoảng 130–295 USD/tháng, chưa gồm AI Runtime, LiveKit và media egress.

Trước khi provision:

1. Bật MFA cho AWS root, không tạo access key mới cho root.
2. Tạo IAM Identity Center hoặc deployment role có quyền theo hạ tầng LIVENTO.
3. Xác nhận region `ap-northeast-2`.
4. Xác nhận chấp nhận ngân sách và kiến trúc MVP nói trên.
5. Cấu hình AWS Budget ở 50%, 80% và 100%.

Không provision hạ tầng trả phí khi năm điều kiện trên chưa hoàn tất.

## 3. Rotate TikTok Client Secret

Đây là thao tác owner-only vì TikTok yêu cầu phiên đăng nhập của chủ app:

1. Đăng nhập TikTok for Developers.
2. Mở app LIVENTO, chọn đúng Sandbox hoặc Production cần rotate.
3. Mở **App details** → **Credentials**.
4. Chọn reset/regenerate Client secret.
5. Xác nhận secret cũ bị vô hiệu hóa.
6. Không chụp màn hình và không dán secret vào chat.
7. Sau khi AWS role và SSM sẵn sàng, chạy:

   ```powershell
   .\scripts\production\Set-LiventoExternalSecret.ps1 -Name TIKTOK_CLIENT_SECRET `
     -KmsKeyId <platform-kms-key-arn>
   ```

8. Nhập secret mới tại prompt ẩn.
9. Force new deployment riêng cho `platform-connector-service`.
10. Kiểm tra OAuth Sandbox end-to-end rồi mới dùng Production.

Client key có thể nhập bằng cùng script với `-Name TIKTOK_CLIENT_KEY`.

## 4. Tạo secret production

Đăng nhập AWS bằng deployment role không phải root, sau đó dry-run:

```powershell
.\scripts\production\Initialize-LiventoSecrets.ps1
```

Kiểm tra danh sách parameter rồi áp dụng:

```powershell
.\scripts\production\Initialize-LiventoSecrets.ps1 `
  -KmsKeyId <platform-kms-key-arn> -Apply
```

Script tạo ngẫu nhiên:

- AES-256-GCM key cho OAuth token và Destination Vault;
- JWT, CSRF, metrics và audit secrets;
- budget, customer entitlement, realtime, stream callback và platform connector internal secrets;
- TikTok OAuth state secret;
- AI Runtime operator-route secret;
- secret riêng cho cầu nối media 1–4 KOL, dùng cùng giá trị tại
  `AI_RUNTIME_MEDIA_SECRET` của ai-connector và
  `AI_CONNECTOR_INTERNAL_SECRET` của stream-service;
- HMAC secret cho manifest Studio Egress ngắn hạn.

Script dùng file tạm có tên ngẫu nhiên trong thư mục tạm của user, chỉ truyền
đường dẫn file cho AWS CLI, ghi đè nội dung rồi xóa trong khối `finally`. Giá trị
không xuất hiện trong command line hoặc log và script từ chối AWS root. Credential
do nhà cung cấp cấp được nhập riêng bằng `Set-LiventoExternalSecret.ps1`.

Sau khi foundation tạo KMS key, khởi tạo riêng TLS và credential cho secure data
node. Lệnh đầu là dry-run; chỉ lệnh sau mới ghi SSM:

```powershell
.\scripts\production\Initialize-LiventoDataPlaneSecrets.ps1
.\scripts\production\Initialize-LiventoDataPlaneSecrets.ps1 `
  -KmsKeyId <platform-kms-key-arn> -Apply
```

Tối thiểu phải nhập các credential ngoài hệ thống sau trước khi deploy AI Studio:

```powershell
.\scripts\production\Set-LiventoExternalSecret.ps1 -Name AI_RUNTIME_VIEWER_TOKEN -KmsKeyId <platform-kms-key-arn>
.\scripts\production\Set-LiventoExternalSecret.ps1 -Name AI_RUNTIME_ADMIN_TOKEN -KmsKeyId <platform-kms-key-arn>
.\scripts\production\Set-LiventoExternalSecret.ps1 -Name LIVEKIT_API_KEY -KmsKeyId <platform-kms-key-arn>
.\scripts\production\Set-LiventoExternalSecret.ps1 -Name LIVEKIT_API_SECRET -KmsKeyId <platform-kms-key-arn>
```

Viewer/admin token do AI Runtime cấp; LiveKit key/secret do LiveKit deployment
hoặc LiveKit Cloud cấp. Không dùng cùng một giá trị cho các nhóm credential này.

## 5. Database và migrations

1. Provision RDS PostgreSQL với `PubliclyAccessible=false`, encryption, deletion
   protection và backup retention tối thiểu 7 ngày.
2. Lưu `DATABASE_URL` với `sslmode=verify-full` vào
   `/livento/prod/shared/DATABASE_URL`.
3. Tạo RDS snapshot và đợi trạng thái `available`.
4. Chạy migrations từ runner có network path tới RDS:

   ```powershell
   .\scripts\production\Invoke-LiventoMigrations.ps1 -SnapshotConfirmed
   ```

Script chỉ cho phép target version 34, xác minh đủ file `000020`–`000034`, từ
chối AWS root và kiểm tra schema version sau khi chạy.

Rollback chỉ thực hiện khi có incident commander, backup đã xác minh và app
version tương thích với down migration. Migration 000021 liên quan ciphertext,
không rollback sau khi production đã ghi token mới nếu chưa có kế hoạch dữ liệu.
Các migration `000025`–`000034` bổ sung cast 1–4 KOL, idempotency khi tạo dự án,
ràng buộc tenant cho AI Runtime, durable canonical comment inbox, binding/cursor
YouTube Live theo tenant, ánh xạ hồ sơ giọng TTS không lộ provider ID và saga
reconciliation không retry clone có kết quả chưa biết, relay grant desktop
hash-at-rest có expiry/revoke, signed webhook inbox có processing lease và
binding Twitch EventSub server-owned tới đúng tenant/session; chỉ
rollback khi toàn bộ collector, phiên provider, tiến trình tạo/xóa hồ sơ giọng,
comment publisher và egress liên quan đã dừng.

## 6. Backend và API HTTPS

1. Build và push 14 image theo `.github/workflows/cd.yml` (13 ECS service và
   Platform Admin cho S1); mỗi image phải có
   SBOM và max-level provenance gắn với digest. Workflow tạo GitHub artifact
   attestation khi repository ở chế độ public.
2. Tải `livento-release-manifest-<commit>` vào `release/`. Từ thư mục cha, chạy
   `sha256sum -c release/livento-images.txt.sha256` và xác minh attestation đã
   công bố theo từng digest. Dùng đường dẫn tuyệt đối tới
   `release/ecs-image-refs.tfvars.json` làm `-var-file` khi lập Terraform plan
   cho ECS. File `release/platform-admin-service.image`
   chứa digest riêng cho trường `image` trong S1 Compose override theo
   [runbook Admin](platform-admin.md).
3. Inject SSM parameter theo từng task role; không đặt plaintext trong task
   definition.
4. Đặt `APP_ENV=production`.
5. Đặt các cờ bắt buộc:

   ```dotenv
   ALLOWED_ORIGINS=https://livento.vercel.app
   PUBLIC_WEB_URL=https://livento.vercel.app
   PUBLIC_API_URL=https://api.livento.me
   TIKTOK_REDIRECT_URI=https://livento.vercel.app/tiktok/oauth/callback
   TIKTOK_SCOPES=user.info.basic
   BUDGET_FAIL_OPEN=false
   CHAT_SIMULATOR_ENABLED=false
   PLATFORM_EVENT_SIMULATOR_ENABLED=false
   LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED=false
   AI_CONTEXT_ALLOW_AI_WITHOUT_CONTEXT=false
   AI_WEBHOOK_SIGNATURE_REQUIRED=true
   PLATFORM_TOKEN_ENCRYPTION_KEY_ID=v1
   AI_RUNTIME_BASE_URL=https://runtime.example.internal
   AI_CONNECTOR_INTERNAL_URL=http://ai-connector-service:8006
   STUDIO_EGRESS_LAYOUT_URL=http://frontend:8080/studio-layout.html
   OTEL_TRACING_ENABLED=false
   OTEL_EXPORTER_OTLP_ENDPOINT=http://172.17.0.1:4318
   OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
   OTEL_TRACE_SAMPLE_RATIO=0.01
   OTEL_DEPLOYMENT_ENVIRONMENT=production
   OTEL_SERVICE_VERSION=<release-git-sha>
   ```

   `AI_RUNTIME_VIEWER_TOKEN`, `AI_RUNTIME_ADMIN_TOKEN`, LiveKit key/secret và
   các secret cầu nối được inject từ SSM. Không dùng operator secret thay cho
   media secret trong production.

6. Publish Collector config bằng
   `Publish-LiventoObservabilityConfig.ps1 -Apply`; module ECS chạy ADOT daemon
   một task trên mỗi app node và ứng dụng bridge gửi OTLP đến host port 4318.
   Bật `enable_xray_write=true` chỉ trên ADOT task role. Chỉ đổi
   `OTEL_TRACING_ENABLED=true` cho canary sau khi Collector và IAM đã sẵn sàng.
7. Gắn ACM certificate `api.livento.me` vào ALB listener 443.
8. Health check từng target `/healthz` và readiness `/readyz`.
9. Tạo Cloudflare proxied CNAME `api` trỏ về ALB DNS name.
10. Đặt SSL/TLS `Full (strict)`, bật WAF và rate limit login/token/webhook.
11. Xác minh `https://api.livento.me/healthz` và trace canary trong X-Ray không
    chứa PII/credential trước khi tăng sampling lên 0.1.

## 7. Vercel production

Owner đăng nhập lại trên máy này:

```powershell
npx --yes vercel@latest login
npx --yes vercel@latest link
```

Chọn existing project đang phục vụ `livento.vercel.app`. Không tạo project mới.
Sau khi backend health pass:

```powershell
npx --yes vercel@latest env add VITE_LIVENTO_API_BASE_URL production
```

Nhập:

```text
https://api.livento.me/api/v1
```

Sau đó deploy production:

```powershell
npx --yes vercel@latest deploy . --prod -y
```

Không đặt TikTok Client secret, platform token, LiveKit secret hoặc AI token
trong Vercel.

## 8. RTMP host allowlist và credential

`BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES` mặc định rỗng và production fail closed.
Không dùng hostname suy đoán, hostname tài liệu cũ hoặc wildcard rộng.

Với từng destination:

1. Owner/creator lấy RTMP hoặc RTMPS ingest URL và stream key từ tài khoản chính
   thức của TikTok, YouTube, Facebook hoặc nền tảng tương ứng.
2. Ghi lại chỉ hostname ingest, không ghi stream key vào ticket/chat.
3. Security review hostname, DNS resolution và quyền phát.
4. Thêm hostname/suffix hẹp vào `BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES`.
5. Redeploy `platform-connector-service`.
6. Nhập URL/key qua Studio Destination Vault; frontend chỉ nhận destination ID.
7. Chạy private test stream, xác nhận redaction và không có credential trong log.
8. Chỉ bật cờ `*_LIVE_RTMP_ENABLED=true` sau khi provider approval đã hoàn tất.

TikTok Login Kit hoặc Content Posting API không tự cấp quyền TikTok LIVE.

## 9. TikTok App Review

Lần review đầu chỉ chọn:

- Product: Login Kit;
- Scope: `user.info.basic`;
- Platform: Web.

Điền portal theo `docs/tiktok-app-review-submission-kit.md`, dùng icon trong
`docs/tiktok-review-assets/`, verify URL property và quay video Sandbox theo đúng
kịch bản end-to-end. Owner phải tự nhấn **Submit for review** vì đây là khai báo
pháp lý gắn với tài khoản developer.

Không submit khi API chưa hoạt động, secret chưa rotate, callback chưa chạy
end-to-end hoặc video chưa thể hiện đúng mọi product/scope đã chọn.

## 10. Release gate tự động

Chạy local gate:

```powershell
.\scripts\production\Test-LiventoProductionReadiness.ps1 -SkipRemote
```

Sau cutover, chạy đầy đủ:

```powershell
.\scripts\production\Test-LiventoProductionReadiness.ps1
```

Sau khi readiness đạt, chạy cổng Studio 2–4 KOL theo
`docs/runbooks/studio-production-e2e.md`. Tối thiểu phải có một lần 2 KOL và một
lần 4 KOL với `-ProductionProvider -Execute`; release đa nền tảng cần truyền các
Destination Vault ID đã được owner phê duyệt.

Trước production canary, chạy cả `Canary` và `Baseline` cho comment relay trong
staging theo `docs/runbooks/comment-relay-canary.md`. Production chỉ chạy profile
`Canary` trên phiên release-test cô lập với `-AllowProduction`; không chạy tải
Baseline trên phiên của khách hàng.

Production chỉ được coi là sẵn sàng khi lệnh đầy đủ trả exit code 0, schema ở
version 34, OAuth Sandbox thành công, bài kiểm thử 2–4 KOL qua provider/LiveKit
đạt và video review không chứa credential.

## 11. Tài liệu TikTok chính thức

- [App Review Guidelines](https://developers.tiktok.com/doc/app-review-guidelines)
- [Login Kit for Web](https://developers.tiktok.com/doc/login-kit-web)
- [Manage User Access Tokens](https://developers.tiktok.com/doc/login-kit-manage-user-access-tokens/)
- [Developer Guidelines](https://developers.tiktok.com/doc/our-guidelines-developer-guidelines/)
