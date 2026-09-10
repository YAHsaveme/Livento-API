# LIVENTO Autoscaling Runbook

## 1. Phạm vi

LIVENTO hỗ trợ hai chế độ autoscaling:

- Base: Kubernetes HPA theo CPU và memory.
- Nâng cao: KEDA cho `ai-connector-service` và `usage-service` theo Kafka lag, CPU và memory.

Autoscaling chỉ thay đổi runtime và deployment, không thay đổi API contract. Frontend vẫn gọi Backend qua Nginx và không gọi AI Runtime trực tiếp.

## 2. Điều kiện bắt buộc

- Kubernetes 1.27 trở lên để dùng `matchLabelKeys` trong topology spread.
- Metrics Server cung cấp `metrics.k8s.io` cho HPA resource metrics.
- Ít nhất hai worker node để có khả năng chịu lỗi thực tế.
- Node autoscaler của nhà cung cấp cloud nếu muốn cấp thêm node khi pod Pending.
- KEDA chỉ bắt buộc khi dùng overlay Kafka.
- Namespace của Prometheus mặc định là `monitoring`; sửa NetworkPolicy nếu cluster dùng tên khác.

Tài liệu chính thức:

- [Kubernetes Horizontal Pod Autoscaling](https://kubernetes.io/docs/concepts/workloads/autoscaling/horizontal-pod-autoscale/)
- [Kubernetes Node Autoscaling](https://kubernetes.io/docs/concepts/cluster-administration/node-autoscaling/)
- [Kubernetes Topology Spread](https://kubernetes.io/docs/concepts/scheduling-eviction/topology-spread-constraints/)
- [KEDA Apache Kafka scaler](https://keda.sh/docs/latest/scalers/apache-kafka/)

## 3. Ma trận capacity ban đầu

| Workload | Request | Limit | Min | Max | CPU | Memory | Ổn định scale-down |
|---|---:|---:|---:|---:|---:|---:|---:|
| nginx | 100m / 128Mi | 500m / 512Mi | 2 | 8 | 60% | 75% | 5 phút |
| auth | 100m / 128Mi | 500m / 512Mi | 2 | 10 | 65% | 75% | 5 phút |
| tenant, AI host, audit | 100m / 128Mi | 500m / 512Mi | 2 | 8 | 65% | 75% | 5 phút |
| platform connector | 200m / 256Mi | 1 CPU / 1Gi | 2 | 16 | 60% | 75% | 5 phút |
| moderation | 200m / 256Mi | 1 CPU / 1Gi | 2 | 16 | 60% | 75% | 5 phút |
| analytics | 200m / 256Mi | 1 CPU / 1Gi | 2 | 8 | 65% | 75% | 5 phút |
| usage | 200m / 256Mi | 1 CPU / 1Gi | 2 | 12 | 60% | 75% | 10 phút |
| stream | 300m / 384Mi | 2 CPU / 1536Mi | 2 | 16 | 60% | 70% | 10 phút |
| AI connector | 300m / 384Mi | 2 CPU / 1536Mi | 2 | 20 | 60% | 70% | 10 phút |
| realtime gateway | 300m / 384Mi | 2 CPU / 1536Mi | 2 | 20 | 55% | 70% | 15 phút |

Đây là baseline. Sau mỗi đợt load test, cần hiệu chỉnh request theo p50/p95 usage và giữ headroom cho burst livestream.

## 4. Triển khai base HPA

Kiểm tra manifest:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/validate-autoscaling.ps1 -Mode Base
kubectl kustomize deployments/k8s
```

Cài Metrics Server nếu cluster chưa có `metrics.k8s.io`, sau đó apply:

```powershell
kubectl apply -k deployments/k8s
kubectl get hpa -n livento
kubectl top pods -n livento
```

Không sửa `spec.replicas` bằng GitOps cho Deployment đã có HPA.

## 5. Triển khai KEDA cho Kafka consumer

KEDA cần được cài trước bằng Helm theo tài liệu chính thức. Sau khi operator và metrics API đã Ready:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/validate-autoscaling.ps1 -Mode Keda
kubectl delete hpa ai-connector-service usage-service -n livento --ignore-not-found
kubectl apply -k deployments/k8s-overlays/keda
kubectl get scaledobject,hpa -n livento
```

Không để HPA native và ScaledObject cùng quản lý một Deployment. Overlay KEDA thay hai HPA native của AI connector và usage service.

Kafka phải có đủ partition. Khi `allowIdleConsumers=false`, số replica consumer hữu ích không vượt quá số partition. Tăng partition trước khi tăng `maxReplicaCount` nếu cần throughput cao hơn.

Production Kafka phải bật TLS/SASL và KEDA `TriggerAuthentication`; không đặt username, password hoặc certificate trực tiếp trong Git.

## 6. Bảo vệ realtime livestream

Kubernetes đặt:

- `REALTIME_KAFKA_GROUP_SCOPE=instance`.
- `REALTIME_INSTANCE_ID` lấy từ `metadata.name`.
- Group mới bắt đầu tại offset mới nhất để không phát lại lịch sử khi scale up.
- Readiness gọi Kafka với timeout 2 giây; pod không nhận kết nối SSE khi broker chưa sẵn sàng.
- Liveness chỉ kiểm tra tiến trình để Kafka outage không tạo vòng lặp restart.
- Scale-down ổn định 15 phút và chỉ giảm tối đa một pod mỗi 120 giây.
- SSE client tiếp tục dùng retry và `Last-Event-ID` hiện có.

Local Docker Compose mặc định `shared` vì chỉ có một realtime gateway. Không chạy nhiều realtime replica với scope `shared`.

## 7. PostgreSQL và connection budget

Mỗi pod có pool riêng. Công thức tối thiểu:

```text
connection_budget >= tổng(replica_thực_tế * DB_MAX_OPEN_CONNS) + kết_nối_vận_hành
```

Base Kubernetes dùng `DB_MAX_OPEN_CONNS=5`, `DB_MIN_CONNS=1`. Production nên dùng PostgreSQL managed kết hợp PgBouncer transaction pooling. Đặt cảnh báo khi active connection vượt 70% giới hạn và không tăng `maxReplicaCount` nếu chưa tăng connection budget.

`DB_MAX_IDLE_CONNS` cũ vẫn được đọc như fallback để tương thích, nhưng cấu hình mới phải dùng `DB_MIN_CONNS`.

## 8. Thành phần stateful

Không scale các Deployment stateful hiện tại bằng HPA:

- PostgreSQL: managed service/operator, replica, backup và failover.
- Redis: managed Redis hoặc Sentinel/Cluster.
- Kafka: managed Kafka hoặc operator; scale broker và partition theo quy trình riêng.
- ClickHouse: operator và shard/replica.
- MinIO: distributed mode trên storage class phù hợp.
- LiveKit/Egress: node pool riêng; Egress scale theo job và tải CPU/GPU.

HPA chỉ tạo pod. Node autoscaler mới cấp thêm máy khi resource request không còn xếp lịch được, vì vậy phải bật Cluster Autoscaler hoặc Karpenter phù hợp với cloud.

## 9. Quan sát và cảnh báo

Theo dõi liên tục:

```powershell
kubectl get hpa -n livento -w
kubectl describe hpa realtime-gateway -n livento
kubectl get pods -n livento -o wide
kubectl top pods -n livento --sort-by=cpu
```

Realtime gateway xuất các metric ít cardinality tại `/metrics`:

- `livento_realtime_sse_subscribers`
- `livento_realtime_events_dropped_total`
- `livento_realtime_kafka_events_received_total`
- `livento_realtime_kafka_events_failed_total`
- `livento_realtime_kafka_topic_state`
- `livento_realtime_kafka_topic_restarts_total`

Endpoint dùng `METRICS_BEARER_TOKEN` trong production. Metric không dùng `tenant_id` làm label.

Cảnh báo production:

- HPA ở `maxReplicas` trên 10 phút.
- Pod Pending do thiếu CPU, memory hoặc topology.
- Pod restart, OOMKilled hoặc readiness fail.
- Kafka consumer lag vượt SLO.
- PostgreSQL connection trên 70% và query wait tăng.
- Tỷ lệ SSE reconnect, event drop và subscriber buffer đầy tăng.
- AI Runtime latency/429 tăng trong khi AI connector scale out.

## 10. Load test và release gate

1. Tăng request HTTP và webhook theo 25%, 50%, 100%, 150% peak dự kiến.
2. Tạo Kafka backlog có kiểm soát và đo thời gian quay về lag 0.
3. Giữ kết nối SSE lâu, scale up/down và xác minh mỗi tenant nhận đúng event.
4. Xác minh scheduler nhiều replica không xử lý trùng; repository đang dùng `FOR UPDATE SKIP LOCKED`.
5. Xác minh DB connection, Kafka partition assignment, chi phí và node provisioning.
6. Chỉ release khi p95 latency, error rate, event loss và reconnect rate nằm trong SLO.

## 11. Rollback

KEDA về HPA native:

```powershell
kubectl delete scaledobject ai-connector-service usage-service -n livento --ignore-not-found
kubectl apply -k deployments/k8s
```

Tạm dừng autoscaling của một service:

```powershell
kubectl delete hpa realtime-gateway -n livento
kubectl scale deployment realtime-gateway -n livento --replicas=2
```

Chỉ đổi realtime về `shared` sau khi đã đưa Deployment về một replica.
