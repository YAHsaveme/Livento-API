# LiveKit tự host trên một máy AWS EC2

Mục đích: thay LiveKit Cloud (gói miễn phí giới hạn 60 phút/tháng) bằng LiveKit server + egress tự chạy,
để không còn hạn mức phút. Egress là bước đẩy hình ra Facebook (RTMP), nên đây là phần tốn CPU.

**Trạng thái:** cấu hình viết theo tài liệu LiveKit, **chưa chạy thử trên máy thật**. Lần chạy đầu tiên là
phép thử. Giữ nguyên key/URL của LiveKit Cloud để quay lại (xem "Quay lại").

## 1. Máy và mạng

- Vùng: `ap-southeast-1` (Singapore), gần Việt Nam nhất.
- Instance: **c7i.2xlarge** (8 vCPU, 16 GB) cho 1 live cùng lúc. Egress dùng 4 đến 6 CPU mỗi live; nếu CPU kín
  thì nâng lên c7i.4xlarge (dừng máy, đổi cỡ, bật lại). Ubuntu 24.04, ổ gp3 50 GB.
- Elastic IP gắn vào máy (IP phải cố định vì LiveKit trả IP này cho client).
- Một domain con, ví dụ `lk.livento.id.vn`, bản ghi `A` trỏ về Elastic IP. **Phải trỏ xong trước khi bật Caddy**,
  nếu không Let's Encrypt cấp chứng chỉ sẽ lỗi.
- Security group (inbound):

  | Cổng | Giao thức | Dùng cho |
  |---|---|---|
  | 22 | TCP | SSH (chỉ IP của bạn) |
  | 80 | TCP | Let's Encrypt (Caddy) |
  | 443 | TCP | Signalling WSS (Caddy -> LiveKit 7880) |
  | 7881 | TCP | WebRTC dự phòng qua TCP |
  | 50000-60000 | UDP | Media WebRTC |

  Outbound: mở hết (egress đẩy RTMP ra Facebook, thường cổng 443 hoặc 1935).
- Không mở 7880 và 6379 ra ngoài (chỉ dùng nội bộ qua Caddy và 127.0.0.1).

## 2. Cài đặt trên máy

```bash
sudo apt-get update && sudo apt-get install -y docker.io docker-compose-v2 git
git clone <repo Livento-API> && cd Livento-API/deployments/livekit-selfhost
cp .env.example .env && chmod 600 .env
# sửa .env: LIVEKIT_DOMAIN, và tạo cặp key riêng (đừng dùng key của Cloud):
#   LIVEKIT_API_KEY=$(openssl rand -hex 8)   LIVEKIT_API_SECRET=$(openssl rand -hex 32)
sudo docker compose up -d
sudo docker compose ps
```

Không dán secret vào chat hay commit `.env`.

## 3. Kiểm tra (trước khi đổi gì ở S1/S2/Web)

1. `curl -sS https://<LIVEKIT_DOMAIN>/` trả về nội dung (hoặc `OK`) và chứng chỉ hợp lệ.
2. `sudo docker compose logs egress | tail`: egress đã kết nối Redis và LiveKit, không có lỗi "chrome failed to start".
3. `sudo docker compose logs livekit | tail`: có dòng báo IP công khai là Elastic IP.
4. Từ S2 (Runtime), dùng `ListRooms` với key mới để chắc S2 tới được domain này. Script mẫu dùng `livekit.api`
   có trong ảnh Runtime (xem lệnh tương tự trong README của đợt triển khai).
5. Phép thử thật: một phiên Studio ngắn, kiểm tra `p0_media_sessions.state` lên `ready` (không còn
   `egress_start_failed`) và hình tới Facebook.

## 4. Chuyển S1, S2 và Web sang LiveKit mới

Cần đổi cùng một bộ (URL mới + cặp key mới):

- S1 `stream-service`: `LIVEKIT_HOST` (dạng `https://<LIVEKIT_DOMAIN>`), `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET`.
- S2 Runtime: `LIVEKIT_URL` (dạng `https://<LIVEKIT_DOMAIN>`, Runtime tự đổi sang `wss`), key và secret.
- Web không giữ key: trình duyệt nhận `livekit_url` và token từ Runtime, nên không phải đổi gì ở Web.

Tập lệnh `apply-livekit.sh` đã dùng ở lần đổi project trước làm đúng việc này; lưu bản backup env trước khi đổi.

## 5. Quay lại LiveKit Cloud

Giữ lại URL và key Cloud cũ (không xóa). Muốn quay lại: khôi phục bản backup env ở S1 và S2 rồi recreate hai dịch vụ.

## 6. Chi phí và giữ cho nó không phình

- c7i.2xlarge Singapore: khoảng 0,41 USD/giờ, khoảng 300 USD/tháng nếu chạy 24/7 (giá niêm yết ngày 12/10/2026).
  Chỉ bật máy khi cần test hoặc live thì trả theo giờ; dừng máy không mất dữ liệu nhưng Elastic IP vẫn tính phí.
- Dữ liệu ra internet AWS tính theo GB (vài Mbps mỗi live). Chưa tra con số cụ thể.
- Phiên bị bỏ quên ở trạng thái `ready` làm egress chạy mãi: bản vá `STREAM_READY_TIMEOUT` (API PR #69) vẫn cần.
- Theo dõi CPU của egress khi có live: nếu kín CPU, hình sẽ giật và ingest Facebook có thể không đạt mức
  `good/excellent` (hệ thống chặn phát khi chưa đạt).

## 7. Chưa kiểm chứng

- Toàn bộ cấu hình trên chưa chạy thật.
- Egress đẩy RTMP lên Facebook từ AWS, phiên bản egress v1.15.0 và livekit-server v1.13.9 với client hiện tại.
- Độ trễ Runtime (VPS Việt Nam) tới LiveKit ở Singapore, và việc UDP 50000-60000 tới được từ S2.
- Người xem Studio sau mạng hạn chế có thể cần TURN (chưa bật; thêm sau nếu có người xem không kết nối được).
