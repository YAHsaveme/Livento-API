# ADR 0003: Kiến trúc AWS MVP tối ưu chi phí

- Trạng thái: Chấp nhận
- Ngày: 2026-08-24
- Phạm vi: MVP LIVENTO tại `ap-northeast-2`

## Bối cảnh

LIVENTO là nền tảng KOL AI livestream đa tenant. Hệ thống hiện có 12 dịch vụ Go HTTP, một publisher agent, PostgreSQL, Redis, Kafka, ClickHouse, kho object, LiveKit và AI Runtime chỉ đọc qua adapter. Mục tiêu của MVP là giảm chi phí cố định nhưng vẫn giữ mức bảo mật tối thiểu có thể vận hành thực tế.

Ràng buộc kinh doanh:

1. Frontend và API phải có TLS, chống DDoS và lọc request cơ bản.
2. Không trả phí NAT Gateway hoặc VPC interface endpoint trong MVP.
3. Ưu tiên Spot và ARM64 cho workload có thể khởi động lại.
4. Không đặt dữ liệu không thể tái tạo trên Spot.
5. Không mở SSH hoặc port nội bộ ra Internet.
6. Không vận hành hai lớp load balancer cho cùng một luồng HTTP.

## Quyết định

### Edge và frontend

- Dùng Cloudflare Free cho DNS/proxy API, DDoS, Free Managed WAF ruleset và một rule rate limiting; frontend hiện được phục vụ từ existing Vercel project.
- Không dùng Route 53, CloudFront, AWS WAF hoặc Amplify Hosting trong phương án mặc định.
- Frontend React/Vite được build thành static asset trên Vercel. Số máy chủ frontend do Livento vận hành là `0`; chuyển framework/host là quyết định riêng theo ADR 0006, không làm song song trong cutover backend.
- Cloudflare proxy `api.livento.vn` đến public ALB qua HTTPS.

### TLS, identity và ingress

- Dùng ACM public certificate không export cho ALB. Chứng chỉ loại này không tính phí khi dùng với dịch vụ AWS tích hợp.
- Dùng Cognito User Pool cho đăng nhập, MFA, social/OIDC và JWT.
- Giữ auth-service cho tenant mapping, workspace membership và RBAC nghiệp vụ nếu cần; không tự xây lại chức năng identity đã có trong Cognito.
- Giữ một public ALB để terminate TLS, health check, path routing, WebSocket/SSE và target group draining.
- Loại Nginx khỏi đường đi production. ALB đã đảm nhiệm chức năng load balancing cần thiết.
- ALB không xử lý media UDP của LiveKit. MVP dùng LiveKit Cloud; nếu tự host sau này phải dùng NLB hoặc public UDP trực tiếp với SG riêng.

### Network

- Một VPC, hai public subnet cho ALB/ECS và hai private database subnet ở hai Availability Zone, cùng một Internet Gateway.
- Không có NAT Gateway và không có interface VPC endpoint.
- EC2 có public IPv4 để đi Internet nhưng Security Group không cho phép inbound trực tiếp.
- RDS dùng subnet group từ hai private database subnet, đặt `PubliclyAccessible=false`; database chỉ có private address trong VPC.
- Không có SSH, bastion hoặc RDP. Quản trị bằng SSM Session Manager và IAM.

### Compute

- Dùng ECS trên EC2 Spot Graviton/ARM64 qua Auto Scaling Group capacity provider.
- ASG app có `min=1`, `desired=1`, `max=2`, Capacity Rebalance và chiến lược `price-capacity-optimized`.
- Mixed instances ưu tiên `m7g.large`, `m6g.large`, `t4g.xlarge` sau khi xác nhận image hỗ trợ `linux/arm64` và loại máy có mặt tại Seoul.
- Chạy 12 dịch vụ Go HTTP và một publisher agent stateless trên một app node ở baseline. ECS vẫn giữ health check, circuit breaker, service deployment và khả năng mở rộng riêng theo service.
- Task chạy `bridge` network mode với dynamic host port để một node chứa nhiều service; ALB target group đăng ký theo instance/port và URL rewrite giữ nguyên hợp đồng bỏ prefix trước đây của Nginx.
- Service Connect chỉ bật cho bốn dịch vụ có luồng gọi nội bộ trực tiếp. Do AWS không hỗ trợ Service Connect TLS với `bridge`, lưu lượng này chỉ nằm trong cùng VPC/SG; khi yêu cầu bảo mật hoặc SLO tăng phải chuyển sang `awsvpc` và Service Connect TLS hoặc service mesh tương đương.
- ADOT Collector chạy dạng daemon trên mỗi ECS node; ứng dụng gửi OTLP HTTP đến địa chỉ Docker bridge của host. Đây là giả định vận hành phải được canary trên AMI/ECS agent trước cutover.
- Dùng Fargate Spot chỉ cho job chịu được gián đoạn và có thể scale về 0: render, transcoding, export, report, replay và backfill.
- Không dùng Fargate Spot cho webhook quan trọng, SSE lâu dài, coordinator hoặc stateful workload.
- Khi cần SLO cao hơn, thêm một task Fargate On-Demand nhỏ cho callback/webhook quan trọng hoặc tăng ASG app lên hai node.

### Data

- PostgreSQL dùng RDS Single-AZ `db.t4g.small`, gp3 mã hóa, backup 7 ngày và `PubliclyAccessible=false`.
- Kafka, ClickHouse và Redis chạy trên một EC2 On-Demand ARM64 riêng (`m7g.xlarge` mặc định) với EBS gp3 mã hóa và `prevent_destroy`. Đây là máy data, không phải Spot.
- Data node chỉ mở Redis TLS `6379`, Kafka SASL/TLS `9094` và ClickHouse native TLS `9440` từ app security group. Không có listener plaintext và không có SSH.
- Private Cloud Map DNS `data.livento.internal` là ngoại lệ Route 53 có phạm vi nội bộ duy nhất, cần để chứng chỉ TLS có server name ổn định; không dùng Route 53 public hosted zone.
- EBS data node được AWS Backup chụp hàng ngày. Kafka replication factor `1` vẫn là single point of failure có chủ đích ở MVP; backup không thay thế diễn tập restore.
- S3 private thay MinIO cho media, artifact và backup; bật Block Public Access, encryption và lifecycle.
- Không dùng ElastiCache, MSK hoặc ClickHouse Cloud ở baseline MVP vì chi phí cố định cao hơn.
- Giảm `DB_MAX_OPEN_CONNS` xuống khoảng `2` mỗi service ở baseline một node; kiểm tra lại bằng load test và connection budget.

### Secret và image

- Ứng dụng chỉ nhận secret qua SSM Parameter Store Standard `SecureString`; Terraform chỉ tham chiếu ARN và không đọc giá trị. Một ngoại lệ là public regional RDS CA bundle dùng SSM Advanced String vì bundle vượt giới hạn 4 KiB của Standard tier.
- RDS dùng `manage_master_user_password`; AWS lưu master bootstrap credential trong Secrets Manager. Credential này chỉ dùng để tạo application role, không inject vào task. `DATABASE_URL` của ứng dụng vẫn nằm trong SSM.
- PostgreSQL client bắt buộc `sslmode=verify-full`, TLS 1.2+ và trust bundle chính thức của AWS; RDS CA identifier được pin để rotation có kiểm soát.
- ECS task role chỉ đọc path `/livento/{environment}/{service}/*`; thay secret phải force new deployment.
- Dùng Docker Hub public chỉ khi công ty chấp nhận image có thể được tải bởi bất kỳ ai.
- Image phải có manifest ARM64, pin bằng digest, có SBOM, quét lỗ hổng và ký image. ECS pull có xác thực để tránh giới hạn anonymous.

## Capacity tối thiểu

| Thành phần | Số lượng MVP khuyến nghị | Ghi chú |
|---|---:|---|
| Frontend server | 0 | Existing Vercel project |
| EC2 app | 1 Spot ARM64 | ECS ASG có thể tăng tối đa 2 |
| EC2 data | 1 On-Demand ARM64 | Kafka, ClickHouse, Redis, EBS |
| RDS | 1 Single-AZ | PostgreSQL tách khỏi compute |
| Fargate Spot | 0 khi rảnh | Chỉ chạy theo job |

Phương án demo rẻ nhất có thể gom app, Kafka, ClickHouse và Redis vào một EC2 Spot, cộng một RDS. Phương án đó có blast radius lớn, downtime khi Spot bị thu hồi và rủi ro dữ liệu nên không phải kiến trúc MVP khuyến nghị.

## Hệ quả

- Chi phí cố định giảm do bỏ Route 53, CloudFront, AWS WAF, NAT Gateway, interface endpoint, Nginx, ECR, ElastiCache và managed Kafka.
- Public subnet không đồng nghĩa public service: ALB là ingress duy nhất; EC2 và RDS không nhận inbound từ Internet.
- Một app node Spot vẫn tạo downtime ngắn khi instance bị thu hồi. ECS phải drain, retry và khởi động lại trên capacity khác.
- Một RDS Single-AZ và một data node On-Demand vẫn là single point of failure. Đây là trade-off được chấp nhận cho MVP.
- ALB access log vào bucket S3 riêng, VPC Flow Logs và application logs vào CloudWatch; KMS key rotation, retention và budget alarm được tạo cùng foundation.
- Không có NAT khiến app/data instance cần public IPv4 để egress qua IGW, nhưng security group không có inbound trực tiếp. Đây là lựa chọn chi phí, không phải mô hình subnet lý tưởng dài hạn.
- Chi phí lớn nhất của livestream thường là media egress, LiveKit và AI Runtime; cần theo dõi riêng, không trộn vào control-plane estimate.

## Điều kiện nâng cấp

- Tăng app ASG `min=2` khi cần zero-downtime deploy hoặc SLO cao hơn.
- Chuyển RDS Multi-AZ khi downtime database không còn chấp nhận được.
- Chuyển Kafka sang managed service hoặc thiết kế lại sang SQS/EventBridge khi chi phí vận hành data node vượt lợi ích.
- Tách ClickHouse cluster khi analytics retention hoặc ingestion vượt khả năng một node.
- Chuyển image proprietary sang ECR/private registry khi rủi ro lộ mã nguồn hoặc supply chain lớn hơn khoản tiết kiệm.

## Rollback

1. Giữ DNS TTL thấp trước migration.
2. Có thể chuyển Cloudflare DNS record về origin cũ nếu ALB mới lỗi.
3. Có thể phục hồi Nginx như target tạm thời, nhưng không chạy đồng thời lâu dài với path routing trùng của ALB.
4. Giữ snapshot RDS, EBS và S3 versioning trước mọi thay đổi data plane.

## Trạng thái triển khai bằng mã

- `infrastructure/modules/aws-mvp-foundation`: VPC, edge, KMS, S3, RDS, ECS capacity provider, logs, alarms và budget.
- `infrastructure/modules/secure-data-node`: Redis/Kafka/ClickHouse TLS-only, private DNS, persistent EBS và AWS Backup.
- `infrastructure/modules/ecs-services`: 13 task/service definitions, least-privilege IAM, dynamic port routing, URL rewrite, autoscaling và node-local ADOT.
- `infrastructure/environments/production`: canonical root giữ nguyên tên để bảo toàn production resource addresses; `deployment_environment` tách staging/production theo [ADR 0007](0007-canonical-terraform-environment-root.md), còn `enable_data_node=false` và `deploy_services=false` cho đến khi các readiness gate được xác nhận.

Terraform chỉ là cấu hình mong muốn. Việc `plan`/`apply`, tạo credential, migration và DNS cutover phải theo [runbook production AWS](../runbooks/aws-production-platform.md); không tự động provision từ workstation hoặc AWS root.
