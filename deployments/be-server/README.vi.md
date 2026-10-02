# Livento BE server: hướng dẫn tóm tắt cho Anh (BẢN NHÁP, chưa chạy thử)

Gói này chạy toàn bộ backend Livento, hai web (Studio, Site) và Caddy trên MỘT máy chủ Linux
(8 vCPU, 10 GB RAM, 60 GB SSD). Máy này KHÔNG chứa: PostgreSQL (máy DB riêng), Runtime/TTS GPU
(máy AI riêng), LiveKit (dùng LiveKit Cloud), Meta/LemonSlice/LLM (dịch vụ ngoài).
Chỉ mở cổng 80 và 443 ra internet. Chưa có gì được triển khai; mọi bước dưới đây Anh tự làm.

## Sơ đồ 4 máy chủ (CHƯA kiểm chứng, chưa thử)

```
 Internet --80/443--> S1 (máy này: BE+FE, 8c/10G/60G) --HTTPS+secret--> S2 (AI Runtime) --> máy GPU (TTS VieNeu, >=12GB VRAM)
                         |  5432 (TLS)                                    | 5432 (TLS), chỉ khi Runtime dùng DB
                         +-----------------> S3 (PostgreSQL 16 + TLS + backup, 6c/8G/50G) <---+
 S4 (6c/8G/50G): GitHub Actions runner + giám sát; KHÔNG giữ bí mật production; KHÔNG nhận kết nối từ Internet.
 Dịch vụ ngoài (chỉ S1/S2 gọi ra): LiveKit Cloud, Meta, LLM, LemonSlice.
```

Tường lửa (mặc định chặn hết chiều vào): Internet->S1: 80, 443. S1->S3: 5432 (TLS). S1->S2: 443 (địa chỉ Runtime, kèm secret chung).
S2->S1: 443 (callback). S2->S3: 5432 nếu Runtime dùng DB. S2->máy GPU: cổng TTS. S4->S1/S2/S3: 9100 (node_exporter).
SSH (22) chỉ từ IP admin. Docker bỏ qua ufw nên phải đặt luật ở firewall của nhà cung cấp.

Hai kiểu mạng: (a) Mạng riêng/VPC của nhà cung cấp (ưu tiên): dùng IP riêng trong `DATABASE_URL` và `AI_RUNTIME_BASE_URL`,
cho PostgreSQL và Runtime chỉ lắng nghe trên giao diện riêng. (b) Qua Internet công cộng: bắt buộc TLS + danh sách IP cho phép
ở firewall (S3 chỉ cho IP S1/S2, S2 chỉ cho S1, máy GPU chỉ cho S2) và `pg_hba.conf` dạng `hostssl` theo từng IP.

S3 (gợi ý): `shared_buffers` 1-2 GB; `max_connections` khoảng 150 (9 dịch vụ x 6 + dự phòng); `pg_hba` chỉ cho IP riêng của S1/S2;
`pg_dump` mỗi đêm, sao chép về S4 hoặc object storage, thử khôi phục mỗi tháng.

S4 (gợi ý): runner chạy bằng user riêng không phải root, ưu tiên Docker rootless, nhãn `livento-ci`, dọn workspace/image sau mỗi job,
giới hạn RAM/CPU, tuyệt đối không để `.env` hay mật khẩu production trên máy này. Giám sát: node_exporter trên S1/S2/S3 + Prometheus/Grafana
hoặc Uptime-Kuma trên S4; cảnh báo khi Redis > 70% bộ nhớ, đĩa > 80%, Kafka lag, kết nối Postgres > 80%. Chi tiết: `README.md`.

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
2. Mục 2: không dùng registry, image build tại máy. Ghi `LIVENTO_API_REF` và `LIVENTO_WEB_REF` (tag/SHA git đã checkout của Livento-API và Livento-Web), đặt `LIVENTO_TAG` (ví dụ SHA ngắn). `WEB_REPO_DIR` là đường dẫn thư mục Livento-Web.
3. Mục 4: `DATABASE_URL` (tài khoản `livento_app`, `sslmode=verify-full`; TLS bắt buộc). Nếu máy DB dùng CA riêng: lưu CA vào `secrets/db-ca.pem` rồi chạy `scripts/render-db-ca-env.sh` (tự ghi `DATABASE_TLS_CA_PEM` vào `.env`, không in ra, chạy lại được).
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
# checkout đúng tag của Livento-API và Livento-Web (ghi vào LIVENTO_API_REF / LIVENTO_WEB_REF)
docker compose build                                   # build tại máy (lâu); đổi tên miền thì phải build lại site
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

Checkout tag mới của hai repo, ghi `LIVENTO_*_REF` và `LIVENTO_TAG` mới vào `.env`, sao lưu DB, `migrate up`, `scripts/preflight.sh`, rồi `docker compose build && docker compose up -d`.
Quay lại: checkout tag cũ của hai repo, khôi phục giá trị cũ trong `.env`, `docker compose build && docker compose up -d`. Chi tiết và rủi ro migration xem `README.md`.

## Checklist chế độ demo (để dùng sau; CHƯA kiểm chứng trên dịch vụ thật)

API PR #22 đã merge (API main `a0f0580`, có `P0_MEDIA_JOIN_*` và migration 000046); Runtime main `4d0f4d3` có `cloud_lemonslice`.
Điều kiện: checkout API đã chứa `a0f0580`; DB là PostgreSQL 16; đã `migrate up` tới 000046 bằng tài khoản migrator (có CREATEROLE);
`livento_app` đã được cấp quyền theo `docs/runbooks/p0-media-join-database-roles.md`; Runtime dùng cùng project LiveKit.
Bật lần lượt, mỗi lần MỘT cờ, rồi `docker compose up -d` và thử một session ngắn:
1. `AI_RUNTIME_CONFIGURED=true`.
2. `LIVENTO_P0_RESCUE_COMMANDS=true` (cần `AI_RUNTIME_ADMIN_TOKEN`; Runtime bật cùng giá trị).
3. `P0_MEDIA_JOIN_ENABLED=true` (`P0_MEDIA_AVATAR_IDENTITY=lemonslice-avatar-agent` phải khớp Runtime).
4. `FACEBOOK_LIVE_RTMP_ENABLED=true` chỉ khi chủ Page đồng ý phát thật.
Máy AI: firewall chỉ cho IP của máy này; không mở route admin của Runtime ra internet.

## Lưu ý

Chưa kiểm chứng gì trên máy thật (xem mục "What is NOT verified" trong `README.md`). Thấy lỗi nào, gửi
TÊN service và dòng log (đã che bí mật), đừng gửi file `.env`.
