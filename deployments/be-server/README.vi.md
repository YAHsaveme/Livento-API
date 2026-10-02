# Livento BE server: hướng dẫn tóm tắt cho Anh (BẢN NHÁP, chưa chạy thử)

Gói này chạy toàn bộ backend Livento, hai web (Studio, Site) và Caddy trên MỘT máy chủ Linux
(8 vCPU, 10 GB RAM, 60 GB SSD). Máy này KHÔNG chứa: PostgreSQL (máy DB riêng), Runtime/TTS GPU
(máy AI riêng), LiveKit (dùng LiveKit Cloud), Meta/LemonSlice/LLM (dịch vụ ngoài).
Chỉ mở cổng 80 và 443 ra internet. Chưa có gì được triển khai; mọi bước dưới đây Anh tự làm.

## Cần chuẩn bị trước (lấy từ người/máy khác)

1. 3 tên miền trỏ về IP máy này: Studio (ví dụ `studio.tenmien.com`), Site (`www.tenmien.com`), API (`api.tenmien.com`).
2. Máy DB: PostgreSQL 16, bật TLS, đã tạo 2 tài khoản (xem `db/roles.sql.example`; nhờ người quản trị DB làm).
   Tài khoản chạy dịch vụ KHÔNG được là chủ database/superuser.
3. LiveKit Cloud: `LIVEKIT_HOST`, `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET`.
4. Máy AI (Runtime): địa chỉ `AI_RUNTIME_BASE_URL` và các token (chưa có thì để tạm, giữ `AI_RUNTIME_CONFIGURED=false`).
5. Meta app: `FACEBOOK_APP_ID`, `FACEBOOK_APP_SECRET`.

## Điền file `.env` (theo thứ tự)

```bash
cd deployments/be-server
cp .env.example .env
chmod 600 .env
nano .env
```

Điền lần lượt các nhóm trong file (mỗi nhóm có chú thích):

1. Mục 1: 3 tên miền + email (`ACME_EMAIL`).
2. Mục 2: `LIVENTO_IMAGE_TAG`, `LIVENTO_STUDIO_TAG`, `LIVENTO_SITE_TAG` (mã phiên bản do team báo, không dùng `latest`).
3. Mục 4: `DATABASE_URL` (tài khoản `livento_app`, `sslmode=verify-full`).
4. Mục 5 và 6: mọi dòng ghi `CHANGE_ME` là mã bí mật. Mỗi dòng một giá trị KHÁC NHAU, tạo bằng
   `openssl rand -hex 32`. Riêng `PLATFORM_TOKEN_ENCRYPTION_KEY`: cất bản sao trong trình quản lý mật khẩu;
   mất khóa này thì các Page đã kết nối phải kết nối lại.
5. Mục 7: LiveKit. Mục 8: Runtime (các mã `AI_RUNTIME_*`, `AI_WEBHOOK_SECRET` phải GIỐNG bên máy AI).
6. Mục 10: Facebook. Cứ giữ nguyên dòng allowlist "inert" ban đầu (xem bên dưới).
7. Mục 11: các cờ P0, MẶC ĐỊNH TẮT (`false`). Đừng bật trừ khi làm theo bước 6 dưới đây.

Không dán `.env` vào chat, Git hay ảnh chụp màn hình.

## Tạo hai file bí mật cho bước migration

```bash
mkdir -p secrets && chmod 700 secrets
echo 'postgres://livento_migrator:MATKHAU@IP_MAY_DB:5432/livento?sslmode=verify-full&sslrootcert=/run/secrets/db_ca_pem' > secrets/migrate_database_url
: > secrets/db-ca.pem          # nếu máy DB dùng CA riêng thì dán chứng chỉ CA vào file này
chmod 644 secrets/*
```

## Chạy trên server (theo đúng thứ tự)

```bash
scripts/preflight.sh                                   # phải báo 0 failure; nó chỉ liệt kê TÊN biến còn thiếu, không in giá trị
docker compose pull                                    # (hoặc docker compose build nếu build tại máy)
docker compose --profile migrate run --rm migrate version
docker compose --profile migrate run --rm migrate up   # SAU KHI đã sao lưu DB (pg_dump)
docker compose up -d redis kafka                       # chờ vài chục giây cho healthy
docker compose up -d                                   # chạy phần còn lại
docker compose ps                                      # tất cả phải (healthy)
curl -fsS https://api.tenmien.com/healthz              # phải trả {"status":"ok",...}
```

## Kết nối Facebook lần đầu (Meta app ở chế độ Development)

1. Trong Meta app > Facebook Login > "Valid OAuth Redirect URIs", thêm đúng:
   `https://studio.tenmien.com/platforms/oauth/callback`
2. Mở Studio, đăng ký, tạo workspace, ĐĂNG NHẬP LẠI, kết nối Page.
3. Lấy `tenant_id` (workspace), `connection_id`, `page_id`. Sửa hai dòng `FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST`
   và `FACEBOOK_LIVE_DEVELOPMENT_TEST_ALLOWLIST` trong `.env` thành cùng một giá trị thật
   (mẫu có sẵn trong file; `environment` là `production`), bật `FACEBOOK_COMMENT_COLLECTOR_ENABLED=true`, rồi:
   `docker compose up -d platform-connector-service`
4. Làm tiếp theo `docs/runbooks/facebook-controlled-live-acceptance.md`.
5. Cờ P0 (mỗi lần bật MỘT cờ, không bật khi đang live):
   - `AI_RUNTIME_CONFIGURED=true` khi máy AI đã chạy.
   - `LIVENTO_P0_RESCUE_COMMANDS=true` (cần `AI_RUNTIME_ADMIN_TOKEN`, và máy AI phải bật cùng giá trị).
   - `P0_MEDIA_JOIN_ENABLED=true` CHỈ KHI API PR #22 đã merge và phiên bản đang chạy đã chứa nó.
   - `FACEBOOK_LIVE_RTMP_ENABLED=true` chỉ khi chủ Page đồng ý phát thật.
   Sau khi sửa `.env`: `docker compose up -d` (tự tạo lại container bị đổi).

## Lệnh hay dùng

```bash
docker compose ps                         # tình trạng
docker compose logs --tail 100 stream-service
docker stats --no-stream                  # RAM/CPU thực tế
df -h /var/lib/docker                     # dung lượng đĩa
docker compose down                       # dừng (KHÔNG xóa dữ liệu; đừng thêm -v)
```

## Cập nhật / quay lại bản cũ

Đổi các `*_TAG` trong `.env` sang bản mới, sao lưu DB, chạy `migrate up`, rồi `docker compose pull && docker compose up -d`.
Quay lại: đặt lại tag cũ rồi `docker compose up -d`. Chi tiết và rủi ro migration xem `README.md`.

## Lưu ý

Chưa kiểm chứng gì trên máy thật (xem mục "What is NOT verified" trong `README.md`). Thấy lỗi nào, gửi
TÊN service và dòng log (đã che bí mật), đừng gửi file `.env`.
