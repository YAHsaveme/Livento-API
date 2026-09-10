# ADR 0001: Chiến lược autoscaling cho LIVENTO

- Trạng thái: Chấp nhận
- Ngày: 2026-07-10

## Bối cảnh

LIVENTO là nền tảng AI livestream đa tenant với ba nhóm workload:

1. HTTP stateless: auth, tenant, AI host, moderation, analytics, audit và gateway.
2. Điều phối livestream và realtime: stream-service, platform connector, AI connector, realtime-gateway.
3. Consumer sự kiện: AI connector và usage service đọc Kafka theo consumer group.

Scale đồng loạt theo CPU không phản ánh chính xác backlog Kafka. Ngoài ra, nếu nhiều realtime-gateway dùng chung một Kafka consumer group thì mỗi sự kiện chỉ đến một pod, khiến kết nối SSE trên pod khác có thể bỏ lỡ cập nhật.

## Quyết định

- Dùng HPA `autoscaling/v2` theo CPU và memory làm cấu hình Kubernetes mặc định.
- Dùng KEDA như overlay tùy chọn cho AI connector và usage service để scale theo Kafka lag kết hợp CPU/memory.
- Mỗi realtime-gateway trên Kubernetes dùng Kafka group riêng theo tên pod và bắt đầu từ offset mới nhất khi group chưa có commit. Mọi gateway đang hoạt động vì thế đều nhận sự kiện mới cho các kết nối SSE cục bộ.
- Giữ tối thiểu hai replica cho workload stateless, thêm scale-down stabilization, rolling update `maxUnavailable: 0`, PDB và graceful drain.
- Bỏ `spec.replicas` khỏi Deployment do HPA quản lý để GitOps không ghi đè quyết định của autoscaler.
- Gán resource request theo ba profile workload; HPA resource utilization chỉ đáng tin cậy khi request được khai báo.
- Giới hạn pool PostgreSQL theo pod bằng `DB_MAX_OPEN_CONNS` và `DB_MIN_CONNS`.
- Không dùng HPA cho PostgreSQL, Redis, Kafka, ClickHouse, MinIO hoặc LiveKit. Các thành phần stateful cần dịch vụ managed hoặc operator chuyên dụng, replication và quy trình failover riêng.

## Hệ quả

- Base Kubernetes chỉ cần Metrics Server, không phụ thuộc KEDA.
- KEDA phản ứng tốt hơn với hàng đợi nhưng phải được cài trước và không được cùng HPA native quản lý một Deployment.
- Mỗi realtime pod tạo consumer group riêng. Cần theo dõi số group và cấu hình thời gian lưu consumer group phù hợp.
- Resource request hiện tại là baseline để load test, không phải con số cố định cho mọi cluster.
- Node autoscaling phụ thuộc nhà cung cấp cloud và phải được bật ở tầng cluster.
- Metric Prometheus không dùng `tenant_id` làm label để tránh cardinality cao và lộ định danh tenant.

## Rollback

1. Xóa ScaledObject nếu đang dùng KEDA.
2. Apply lại base `deployments/k8s` để khôi phục HPA native.
3. Khi cần đóng băng capacity, xóa HPA của service bị ảnh hưởng và scale Deployment về hai replica.
4. Chỉ đặt `REALTIME_KAFKA_GROUP_SCOPE=shared` sau khi realtime-gateway đã quay về một replica.
