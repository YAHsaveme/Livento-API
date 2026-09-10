# LIVENTO AWS MVP Cost-Optimized Runbook

> Tài liệu này giải thích quyết định chi phí và capacity. Trình tự provision,
> secret, migration, canary và rollback hiện hành nằm tại
> [runbook nền tảng AWS production](aws-production-platform.md). Khi hai
> tài liệu khác nhau, runbook production mới hơn là nguồn vận hành có thẩm quyền.

## 1. Mục tiêu

Runbook này triển khai kiến trúc trong [ADR 0003](../adr/0003-cost-optimized-aws-mvp.md): chi phí thấp, hai public subnet, không NAT Gateway, backend ECS trên EC2 Spot ARM64 và Security Group chặt.

Sơ đồ:

- [PNG](../diagrams/livento-aws-mvp-cost-optimized.png)
- [Nguồn AWS Diagram MCP](../diagrams/livento-aws-mvp-cost-optimized.py)
- [Nguồn Eraser](../diagrams/livento-aws-mvp-cost-optimized.eraserdiagram)

## 2. Câu trả lời kiến trúc

| Vấn đề | Quyết định MVP | Lý do |
|---|---|---|
| Route 53 và AWS WAF | Cloudflare Free | DNS, CDN, DDoS, WAF cơ bản và rate limit với chi phí cố định bằng 0 |
| CloudFront | Không dùng cho frontend | Vercel phục vụ static frontend hiện tại |
| ALB và Nginx | Giữ ALB, bỏ Nginx | Tránh hai lớp LB; ALB có TLS, health check, path routing và draining |
| EC2 Docker hay ECS | ECS trên EC2 Spot | Giá compute như EC2 nhưng có scheduler, health và rolling deploy |
| ARM hay x86 | ARM64 mặc định | Graviton tiết kiệm hơn; build multi-arch nếu dependency chưa hỗ trợ |
| Fargate Spot | Chỉ burst job | Scale về 0, không giữ task chờ lâu |
| EC2 Spot | 12 Go HTTP service và một publisher agent | Tận dụng bin packing và chịu được restart |
| Data stateful | EC2 On-Demand riêng | Không đặt Kafka/ClickHouse/Redis bền vững trên Spot |
| Public subnet | Có, hai AZ | Egress qua IGW; không NAT và endpoint interface |
| RDS trong public subnet | `PubliclyAccessible=false` | Chỉ có private address, SG chỉ nhận từ app |
| ECR | Docker Hub public có điều kiện | Rẻ nhưng image bị công khai; phải pin digest, scan và ký |
| Secret | SSM Parameter Store Standard | Không tính thêm phí cho standard parameter; đủ cho MVP |
| ACM | Có | TLS miễn phí cho public certificate không export gắn ALB |
| Cognito | Có | Identity, MFA, federation và JWT; giảm code auth nhạy cảm |
| Amplify | Không chọn mặc định | Frontend production hiện được quản lý trên Vercel; Amplify là phương án AWS-native |
| LiveKit | LiveKit Cloud | ALB không chuyển tiếp UDP media; tự host cần NLB/public UDP riêng |

## 3. Luồng request

1. Người dùng tải frontend từ `livento.vercel.app` trên Vercel.
2. Đăng nhập qua Cognito; frontend nhận access token ngắn hạn.
3. API request đến `api.livento.me`, Cloudflare proxy qua HTTPS đến ALB.
4. ALB chỉ chấp nhận port 443 từ dải IP Cloudflare và route theo path đến ECS target group.
5. ECS service xác thực JWT, `tenant_id`, `workspace_id` và RBAC trước khi truy cập data.
6. Stream-service gọi LiveKit Cloud; platform connector gọi TikTok; AI connector gọi AI Runtime.
7. Media upload trực tiếp S3 bằng presigned URL ngắn hạn; không proxy file lớn qua API.

## 4. Security Group bắt buộc

### `sg-alb`

| Hướng | Protocol/port | Source hoặc destination | Ghi chú |
|---|---|---|---|
| Inbound | TCP 443 | Cloudflare IPv4 và IPv6 CIDR chính thức | Không dùng `0.0.0.0/0` |
| Outbound | TCP 8001-8011 | `sg-app` | Chỉ các port service LIVENTO |

Cloudflare CIDR phải được đồng bộ tự động từ danh sách chính thức. Pipeline phải fail closed: nếu tải danh sách lỗi, giữ rule cũ, không thay bằng Internet-wide CIDR.

### `sg-app`

| Hướng | Protocol/port | Source hoặc destination | Ghi chú |
|---|---|---|---|
| Inbound | TCP dynamic host port | `sg-alb` | ALB đăng ký target instance/port; không mở 22, 80, 443 từ Internet |
| Outbound | TCP 5432 | `sg-rds` | PostgreSQL |
| Outbound | TCP 6379 | `sg-data` | Redis |
| Outbound | TCP 9094 | `sg-data` | Kafka SASL/TLS, không có listener plaintext |
| Outbound | TCP 9440 | `sg-data` | ClickHouse native TLS |
| Outbound | TCP 443 | `0.0.0.0/0`, `::/0` | AWS API, Docker Hub, LiveKit, AI Runtime, TikTok |
| Outbound | UDP/TCP 53 | VPC resolver | DNS |

### `sg-data`

| Hướng | Protocol/port | Source hoặc destination | Ghi chú |
|---|---|---|---|
| Inbound | TCP 6379, 9094, 9440 | `sg-app` | Redis/Kafka/ClickHouse TLS-only; không có Internet inbound |
| Outbound | TCP 443 | `0.0.0.0/0`, `::/0` | SSM, update, backup S3 |
| Outbound | UDP/TCP 53 | VPC resolver | DNS |

### `sg-rds`

| Hướng | Protocol/port | Source hoặc destination | Ghi chú |
|---|---|---|---|
| Inbound | TCP 5432 | `sg-app` | Không dùng CIDR nếu SG reference đủ |
| Outbound | Mặc định stateful response | Không mở thêm nếu không cần | RDS trả response theo stateful SG |

### Quy tắc cứng

- Không có inbound SSH/RDP ở mọi SG.
- EC2 bắt buộc IMDSv2, encrypted gp3, IAM instance profile và SSM Agent.
- Không gán IAM access key tĩnh trong container.
- RDS đặt `PubliclyAccessible=false`, storage encryption, deletion protection và backup 7 ngày.
- S3 bật Block Public Access ở account và bucket; presigned URL có TTL ngắn.
- CloudTrail, VPC Flow Logs ở mức phù hợp và CloudWatch alarm cho thay đổi SG/IAM.

## 5. ECS capacity provider

### EC2 Spot provider: `cp-app-spot-arm64`

- ASG: `min=1`, `desired=1`, `max=2`.
- Architecture: `arm64`.
- Candidate types: `m7g.large`, `m6g.large`, `t4g.xlarge`.
- Allocation: `price-capacity-optimized`.
- Bật Capacity Rebalance và ECS managed draining.
- ECS capacity provider: managed scaling bật; target capacity khoảng 80-90% để có headroom.
- Base service count là một task cho mỗi trong 13 process khi tổng CPU/memory vừa một node.
- `DB_MAX_OPEN_CONNS=2`, `DB_MIN_CONNS=0` hoặc `1` cho mỗi service ở baseline; hiệu chỉnh bằng load test.

Không khóa duy nhất một instance type. Pool đa dạng giảm xác suất thiếu Spot. Dùng task definition riêng cho ARM64 và pin image digest.

### Fargate Spot provider: `FARGATE_SPOT`

Chỉ dùng cho:

- render/transcode có checkpoint;
- export báo cáo;
- replay và backfill;
- batch AI generation có idempotency key;
- tác vụ có retry queue và DLQ.

Không dùng cho:

- realtime-gateway và SSE/WebSocket lâu dài;
- webhook/callback quan trọng;
- stream coordinator;
- Kafka, ClickHouse, Redis hoặc database;
- job không thể resume.

Fargate Spot có thể bị dừng với cảnh báo hai phút và không tự fallback sang Fargate On-Demand. Nếu cần một phần capacity ổn định, strategy có thể đặt `FARGATE base=1` rồi phân bổ phần còn lại sang `FARGATE_SPOT`; đây là phân bổ chủ động, không phải automatic fallback. Muốn chạy lại job bị thiếu Spot trên On-Demand, scheduler của LIVENTO phải phát hiện timeout và submit task mới với capacity provider khác.

## 6. Data plane

### PostgreSQL

- RDS PostgreSQL Single-AZ `db.t4g.small`.
- gp3 20-50 GiB, autoscaling storage có giới hạn.
- Backup retention 7 ngày; snapshot trước migration.
- Kết nối TLS và rotate credential bằng quy trình Parameter Store + ECS redeploy.
- Không cho analytics query nặng chạy trực tiếp trên primary.

### Kafka, ClickHouse và Redis

- Một EC2 On-Demand ARM64 riêng, mặc định `m7g.xlarge`, gắn EBS gp3 mã hóa và persistent.
- Module `infrastructure/modules/secure-data-node` bootstrap ba container được pin digest, TLS-only; quản trị qua SSM, không SSH.
- Redis dùng TLS 6379, Kafka dùng SASL/TLS 9094, ClickHouse dùng native TLS 9440 và private DNS `data.livento.internal`.
- Kafka replication factor `1` ở MVP là single point of failure được chấp nhận có chủ đích.
- ClickHouse snapshot/export định kỳ sang S3; dữ liệu analytics có thể replay từ event source nếu có.
- Redis chỉ giữ cache/ephemeral state; không coi Redis là source of truth.
- Không publish port 6379, 9092, 8123 hoặc 9000 ra public interface.

## 7. SSM Parameter Store

Path convention:

```text
/livento/prod/shared/DATABASE_URL
/livento/prod/auth-service/COGNITO_USER_POOL_ID
/livento/prod/stream-service/LIVEKIT_API_SECRET
/livento/prod/platform-connector-service/TIKTOK_CLIENT_SECRET
```

IAM policy phải giới hạn theo service path. Task definition tham chiếu Parameter Store qua `secrets`, không ghi plaintext vào environment file, image, source code hoặc log.

Khi đổi secret:

1. Tạo version mới của `SecureString`.
2. Chạy smoke test credential ở môi trường staging.
3. Force new ECS deployment của đúng service.
4. Xác nhận task mới healthy.
5. Thu hồi credential cũ.

Parameter Store không tự cập nhật environment của task đang chạy; task phải được khởi động lại.

## 8. Docker Hub public guardrail

Docker Hub public tiết kiệm storage/transfer của ECR nhưng làm image có thể được tải công khai. Chỉ dùng khi chấp nhận rủi ro sở hữu trí tuệ.

Release gate:

1. Build `linux/arm64`; multi-arch chỉ khi local/dev cần x86.
2. Không copy `.env`, key, token hoặc source không cần thiết vào image.
3. Tạo SBOM và quét Trivy ở mức `HIGH,CRITICAL`.
4. Ký image và xác minh chữ ký trong deployment pipeline.
5. Deploy bằng digest `repo@sha256:...`, không dùng `latest`.
6. ECS login Docker Hub bằng token read-only để tránh anonymous pull limit.
7. Cache image trên host; không đặt `imagePullPolicy` tương đương always nếu digest không đổi.

## 9. Cloudflare và ALB

- Cloudflare SSL/TLS mode: `Full (strict)`.
- Origin certificate: ACM certificate gắn ALB cho `api.livento.me`.
- DNS record API: proxied.
- WAF: bật Free Managed Ruleset.
- Rate limit rule đầu tiên dành cho login/token/webhook endpoint có rủi ro cao nhất.
- Origin lock: `sg-alb` chỉ nhận Cloudflare CIDR. Có thể bổ sung Authenticated Origin Pulls/mTLS khi quy trình certificate đã ổn định.
- ALB idle timeout phải lớn hơn heartbeat interval của SSE/WebSocket; client vẫn phải reconnect có backoff và resume token/`Last-Event-ID`.

## 10. Số máy chủ và cách đặt FE/BE

### MVP khuyến nghị

| Loại | Số lượng | Nơi chạy |
|---|---:|---|
| FE server | 0 | Vercel |
| BE app server | 1 | EC2 Spot ARM64, ECS capacity provider |
| Batch server | 0 khi rảnh | Fargate Spot theo job |
| Data server | 1 | EC2 On-Demand ARM64 + EBS |
| Database server | 1 managed instance | RDS PostgreSQL Single-AZ |

FE và BE không đặt chung máy. Frontend là static asset trên edge; backend là private target sau ALB; database nằm ngoài app compute. Tổng baseline là `2 EC2 + 1 RDS`, không phải 11 máy cho 11 microservice.

### Demo siêu tiết kiệm

`1 EC2 Spot + 1 RDS`: gom toàn bộ app, Kafka, ClickHouse và Redis. Chỉ dùng cho demo hoặc dữ liệu có thể tái tạo; không dùng cho khách hàng trả phí.

### Mốc nâng cấp đầu tiên

`2 EC2 Spot app + 1 EC2 On-Demand data + RDS Multi-AZ`: dùng khi có khách hàng trả phí, cần rolling deploy không downtime và chịu lỗi một app node.

## 11. Dự toán chi phí

Con số dưới đây là khoảng ngân sách để quyết định, không phải báo giá. Giá Spot, LCU, public IPv4, data transfer và tỷ giá thay đổi theo thời điểm. Xác nhận lại bằng AWS Pricing Calculator trước khi mua.

| Thành phần | Khoảng USD/tháng | Giả định |
|---|---:|---|
| Cloudflare DNS/WAF + Vercel frontend | Theo gói hiện hành | Xác nhận quota và pricing trước cutover |
| ALB + LCU | 18-35 | Traffic MVP thấp |
| Public IPv4 | 20-35 | ALB hai AZ + hai EC2; AWS tính phí từng địa chỉ |
| EC2 Spot ARM64 app | 25-55 | Một node, Spot biến động |
| EC2 On-Demand ARM64 data + EBS | 35-80 | Một node nhỏ/vừa |
| RDS t4g.small + gp3 | 30-65 | Single-AZ, storage nhỏ |
| S3, CloudWatch, backup | 5-25 | Retention giới hạn |
| Cognito | 0 ở quy mô nhỏ | Phụ thuộc MAU và tier |
| Tổng control/data plane | 130-295 | Chưa gồm AI, LiveKit và media egress |

Phải tách budget cho LiveKit/media bandwidth và AI Runtime. Hai mục này có thể vượt toàn bộ chi phí API/database khi số phiên livestream tăng.

## 12. Observability và cảnh báo

- ALB: 5xx, target 5xx, unhealthy target, p95 target response time, rejected connection.
- ECS/EC2: CPU, memory, disk, task restart, Spot interruption, pending task.
- RDS: connection count, free memory, storage, CPU, replica lag nếu có.
- Kafka: consumer lag, disk usage, under-replicated partition.
- ClickHouse: insert errors, merge backlog, disk usage, query latency.
- Security: SG/IAM change, failed Cognito login burst, Cloudflare WAF block, unusual egress.
- Cost: AWS Budget 50%, 80%, 100%; anomaly detection; tag `service`, `environment`, `owner`, `cost-center`.

## 13. Trình tự triển khai

1. Build và kiểm thử image ARM64; tạo SBOM, scan và ký.
2. Tạo VPC, hai public app subnet, hai private database subnet, IGW, route table và SG.
3. Tạo RDS private-access-only; khởi tạo data-plane secret trước khi bật data EC2 On-Demand.
4. Tạo ECS cluster, ASG Spot ARM64, capacity provider và task roles.
5. Tạo Parameter Store paths; deploy đúng 13 ECS process bằng immutable digest với health check/circuit breaker.
6. Tạo ALB, target groups, ACM certificate và listener rule.
7. Cấu hình Cognito, JWT validation và tenant authorization.
8. Deploy frontend production lên existing Vercel project.
9. Cấu hình Cloudflare proxy, Full (strict), WAF và rate limit.
10. Chỉ chuyển DNS sau smoke test qua origin hostname và canary tenant.

## 14. Release gate

- Không có inbound `0.0.0.0/0` hoặc `::/0` đến EC2/RDS.
- ALB port 443 chỉ có Cloudflare CIDR.
- `PubliclyAccessible=false` trên RDS.
- SSM Session Manager hoạt động; port 22 không tồn tại trong SG.
- ECS task role không đọc parameter của service khác.
- Image chạy được trên ARM64 và deploy bằng digest.
- Spot interruption test không làm mất job; job retry idempotent.
- Backup RDS/EBS/ClickHouse restore thử thành công.
- SSE/WebSocket reconnect được sau target drain.
- Tenant isolation test chặn cross-tenant ID và cross-workspace access.

## 15. Tài liệu chính thức

- [Cloudflare WAF Managed Rules](https://developers.cloudflare.com/waf/managed-rules/)
- [Cloudflare Authenticated Origin Pulls với ALB](https://developers.cloudflare.com/ssl/origin-configuration/authenticated-origin-pull/aws-alb-integration/)
- [AWS public/private RDS](https://docs.aws.amazon.com/AmazonRDS/latest/gettingstartedguide/security-public-private.html)
- [AWS Internet Gateway](https://docs.aws.amazon.com/vpc/latest/userguide/VPC_Internet_Gateway.html)
- [ECS Fargate Spot](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-capacity-providers.html)
- [ECS ARM64](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/ecs-arm64.html)
- [SSM Session Manager](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager.html)
- [ECS và Parameter Store](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/secrets-envvar-ssm-paramstore.html)
- [SSM pricing](https://aws.amazon.com/systems-manager/pricing/)
- [Secrets Manager pricing](https://aws.amazon.com/secrets-manager/pricing/)
- [ACM pricing](https://aws.amazon.com/certificate-manager/pricing/)
- [Cognito pricing](https://aws.amazon.com/cognito/pricing/)
- [ALB pricing](https://aws.amazon.com/elasticloadbalancing/pricing/)
- [Docker Hub pull limits](https://docs.docker.com/docker-hub/usage/pulls/)
