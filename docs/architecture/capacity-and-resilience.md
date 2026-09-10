# Capacity va resilience cho LIVENTO

## 1. Khong quy doi viewer thanh API pod

Mot trieu viewer video phai ket noi Amazon IVS/CDN hoac CDN cua TikTok/YouTube/Meta. Backend LIVENTO chi nhan control request, chat event can xu ly, commerce command va telemetry da lay mau. Neu mot trieu viewer mo SSE den Go gateway, kien truc da sai truoc khi autoscaling bat dau.

Cong thuc capacity cho tung workload:

```text
required_tasks = ceil(peak_rps / proven_rps_per_task / target_utilization)
required_partitions = max(throughput_partitions, consumer_parallelism, hot_session_shards)
headroom = 30% binh thuong, 100% truoc flash sale
```

`proven_rps_per_task` chi duoc lay tu load test tren cung architecture, database latency va payload production.

## 2. Capacity gate theo giai doan

| Gate | MVP co tra phi | Growth | Su kien sieu lon |
|---|---:|---:|---:|
| App node | 2 Spot ARM64 + 1 On-Demand base | 3 AZ, mixed capacity | Pre-scale 2x, reserved/on-demand base |
| Critical task | 2 task/2 AZ | 3+ task/3 AZ | Theo RPS va queue lag |
| Aurora | Multi-AZ, writer | Writer + reader | RDS Proxy + reader autoscaling/capacity prewarm |
| Kafka/MSK | 3 broker, RF=3 | Partition theo benchmark | Pre-split hot topic, quota va lag alarm |
| Redis | Primary + replica Multi-AZ | Cluster mode | Shard theo session/tenant |
| Video | IVS/provider CDN | Xin quota som | Quota da duyet + rehearsal |
| Chat | Provider chat | Quota + moderation async | Shard/coalesce + degrade mode |

Quota IVS mac dinh khong du cho mot trieu viewer: concurrent views mac dinh 15.000 moi region va co the xin tang. Quota phai duoc duyet truoc, khong doi den ngay campaign.

## 3. SLO ban dau

| Luong | SLO | Guardrail |
|---|---|---|
| Control API | 99,9%; p95 < 250 ms | Shed request khong quan trong truoc |
| Tao order/giu ton | 99,95%; p95 < 500 ms | Khong fail open, idempotent |
| Webhook thanh toan | 99,99% ingest | ACK sau durable write, DLQ |
| Dashboard realtime | p95 event < 2 giay | Resume, replay gap alarm |
| AI response | p95 < 3 giay text, < 6 giay TTS | Downgrade theo backlog/budget |
| Analytics | Freshness < 60 giay | Khong anh huong transaction |
| RPO/RTO order | RPO gan 0, RTO < 15 phut | PITR va restore rehearsal |

## 4. Autoscaling signals

- API: CPU, memory, request concurrency, p95, 5xx va target response time.
- Realtime: active connection, outbound bytes, slow-consumer drop, reconnect rate va file descriptor.
- AI/usage/analytics consumer: Kafka lag, oldest event age, processing time va DLQ rate.
- Commerce: command queue age, inventory contention, database borrow latency va webhook backlog.
- Node: pending task/pod, Spot interruption, disk pressure va AZ imbalance.

Scale-up nhanh, scale-down cham. Realtime va stream coordinator drain toi thieu 120 giay; consumer chi commit offset sau durable side effect.

## 5. Degradation ladder

| Cap | Dieu kien | Hanh dong |
|---|---|---|
| D0 | Binh thuong | Day du AI, analytics va realtime |
| D1 | p95/queue lag tang | Lay mau analytics, coalesce reaction/viewer counter |
| D2 | AI backlog cao | Model nhe, giam frame/TTS frequency, canned response da duyet |
| D3 | Data plane ap luc | Read-only dashboard phu, tam dung export/backfill |
| D4 | Commerce nguy cap | Giu auth/order/webhook; tat AI video va tinh nang khong cot loi |
| D5 | Sai lech ton kho/thanh toan | Tam dung mua hang, khong fail open; video van phat |

## 6. Failure drills bat buoc

1. Ngat mot ECS node/AZ trong luc dang live; stream control va webhook khong mat.
2. Spot interruption; task drain, job retry khong tao trung asset/order.
3. Kafka broker fail; RF=3 van ghi duoc, lag hoi phuc trong SLO.
4. Aurora failover; RDS Proxy va retry bounded khong gay retry storm.
5. Redis failover; cache miss tang nhung order van dung.
6. AI runtime timeout; D2 kich hoat, chat va commerce tiep tuc.
7. Platform API 429/5xx; circuit breaker, jitter, DLQ va reconciliation.
8. Webhook trung/dao thu tu; state machine khong lui trang thai.
9. Slow-client storm; gateway drop co kiem soat va reconnect co backoff.
10. Restore backup vao account/cluster cach ly; xac minh RPO/RTO bang du lieu that da an danh.
