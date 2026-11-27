# Runbook nền tảng AWS production Livento

Ngày cập nhật: 2026-08-24

## Phạm vi và nguyên tắc an toàn

Runbook này đưa hạ tầng trong `infrastructure/environments/production` từ trạng
thái chưa provision đến canary production. Nó không cho phép tự ý chạy
`terraform apply`, thay DNS, ghi secret hay tạo tài nguyên trả phí. Mọi thao tác
thay đổi AWS phải dùng deployment role không phải root, có plan được review và
được chủ tài khoản xác nhận ngân sách.

Dự án AI tại `../ai-livestream-commerce-vn` là nguồn chỉ đọc.
Livento chỉ cấu hình `AI_RUNTIME_BASE_URL` và credential do AI Runtime cấp; không
chạy Terraform, migration hoặc script nào trong dự án AI.

Hai công tắc production mặc định đều tắt:

- `enable_data_node=false`: chưa tạo Redis/Kafka/ClickHouse node;
- `deploy_services=false`: chưa tạo 13 ECS application services.

Foundation vẫn tạo tài nguyên có phí gồm ALB, ECS app capacity, RDS, S3, logs và
IPv4. Chỉ apply sau khi review plan và budget.

## 1. Điều kiện trước khi bắt đầu

1. AWS root đã bật MFA và không có access key; operator dùng IAM Identity Center
   hoặc deployment role giới hạn quyền.
2. Terraform remote state và GitHub OIDC đã được bootstrap theo
   [runbook bootstrap](aws-terraform-bootstrap.md).
3. Region, ACM certificate, domain, ngân sách, RPO/RTO, LiveKit và AI Runtime đã
   được chủ hệ thống xác nhận. Mặc định kiến trúc là Seoul `ap-northeast-2`.
4. Cloudflare đang proxy domain API với SSL/TLS `Full (strict)`; chưa đổi origin
   cho đến giai đoạn canary.
5. Đã tạo secret base64url 43–128 ký tự trong password manager. Cùng một giá trị
   sẽ được đặt vào Cloudflare Request Header Transform Rule
   `X-Livento-Origin-Verify` và secret CI
   `TF_VAR_cloudflare_origin_verify_token`; không ghi vào tfvars hoặc log. Giá trị
   này nằm trong Terraform state đã mã hóa; nếu state bị lộ, phải xoay token ở cả
   Cloudflare và pipeline trước lần triển khai tiếp theo.
6. Có cửa sổ migration, incident commander, người có quyền rollback DNS và người
   có quyền restore RDS/EBS.

Không tiếp tục nếu AWS CLI trả về ARN kết thúc bằng `:root`.

## 2. Xác minh mã trước plan

Chạy từ root repository Livento-API:

```powershell
terraform fmt -check -recursive infrastructure
terraform -chdir=infrastructure/modules/aws-mvp-foundation init -backend=false
terraform -chdir=infrastructure/modules/aws-mvp-foundation validate
terraform -chdir=infrastructure/modules/ecs-services init -backend=false
terraform -chdir=infrastructure/modules/ecs-services validate
terraform -chdir=infrastructure/modules/secure-data-node init -backend=false
terraform -chdir=infrastructure/modules/secure-data-node validate
terraform -chdir=infrastructure/environments/production init -backend=false
terraform -chdir=infrastructure/environments/production validate
go test ./pkg/contract
.\scripts\production\Test-LiventoAIRuntimeCompatibility.ps1
.\scripts\production\Test-LiventoProductionReadiness.ps1 -SkipRemote
```

AI compatibility probe phải chạy trên checkout AI Runtime sạch, đúng commit và
OpenAPI hash đã review. Probe chỉ đọc; nếu source AI đổi, dừng release và cập
nhật adapter/manifest phía Livento sau khi review, không sửa dự án AI.

CI phải qua build/test/race, vet/govulncheck, dependency audit, secret scan, SBOM,
image scan, provenance/attestation, IaC policy và Terraform validation trước khi
tạo release manifest.

## 3. Plan và tạo foundation

Sao chép hai file mẫu, sau đó điền giá trị thật nhưng không commit:

```powershell
Copy-Item infrastructure/environments/production/backend.hcl.example `
  infrastructure/environments/production/backend.hcl
Copy-Item infrastructure/environments/production/terraform.tfvars.example `
  infrastructure/environments/production/terraform.tfvars
```

Giữ `enable_data_node=false`, `deploy_services=false` và `image_refs={}`. Khởi
tạo remote backend và tạo plan bất biến:

```powershell
terraform -chdir=infrastructure/environments/production init `
  -backend-config=backend.hcl
terraform -chdir=infrastructure/environments/production plan `
  -out=foundation.tfplan
terraform -chdir=infrastructure/environments/production show `
  -json foundation.tfplan
```

Review phải xác nhận:

- account/region đúng; không có destroy hoặc replacement ngoài dự kiến;
- ALB chỉ nhận Cloudflare CIDR trên 443; không có SSH hay app/data/RDS public
  inbound;
- mọi application listener rule đồng thời yêu cầu
  `X-Livento-Origin-Verify`; request thiếu/sai token rơi về fixed 404;
- hai public app subnet và hai private database subnet;
- RDS private, mã hóa, backup 7 ngày, deletion protection và final snapshot;
- S3 Block Public Access, KMS, versioning, lifecycle và TLS-only;
- ECS app dùng ARM64 Spot, IMDSv2, SSM, encrypted disk và không có SSH;
- SNS incident topic dùng customer-managed KMS, chỉ CloudWatch alarm cùng account
  và prefix Livento được publish; alarm có cả hành động ALARM lẫn OK;
- budget/incident email là `livento495@gmail.com` và các ngưỡng đã được duyệt.

Chỉ người được phê duyệt mới apply đúng file plan đã review:

```powershell
terraform -chdir=infrastructure/environments/production apply foundation.tfplan
```

Không chạy apply lại bằng cấu hình thay đổi mà chưa tạo plan mới.

## 4. Khởi tạo cấu hình và secret

Lấy KMS ARN từ output, không sao chép master database secret vào task:

```powershell
terraform -chdir=infrastructure/environments/production output `
  -raw platform_kms_key_arn
```

Mọi script đều dry-run mặc định. Review danh sách trước, sau đó mới dùng
`-Apply` với KMS key vừa tạo:

```powershell
.\scripts\production\Initialize-LiventoSecrets.ps1
.\scripts\production\Initialize-LiventoDataPlaneSecrets.ps1
.\scripts\production\Publish-LiventoObservabilityConfig.ps1

.\scripts\production\Initialize-LiventoSecrets.ps1 `
  -KmsKeyId <platform-kms-key-arn> -Apply
.\scripts\production\Initialize-LiventoDataPlaneSecrets.ps1 `
  -KmsKeyId <platform-kms-key-arn> -Apply
.\scripts\production\Publish-LiventoObservabilityConfig.ps1 -Apply
```

Nhập credential ngoài hệ thống bằng prompt ẩn của
`Set-LiventoExternalSecret.ps1`: LiveKit, AI Runtime viewer/admin token và các
OAuth/API key đã được nhà cung cấp cấp. Không truyền giá trị secret trực tiếp
trong command line, `.tfvars`, GitHub variable, log hoặc ảnh chụp.
Mọi lần gọi script này trong production phải truyền
`-KmsKeyId <platform-kms-key-arn>` để execution role chỉ cần đúng một customer
managed key đã giới hạn qua SSM.

TikTok client key/secret là release gate mặc định vì task definition tham chiếu
trực tiếp hai parameter này. Webhook verify token TikTok cùng verify/signing
secret Facebook, Instagram, YouTube, Twitch, Shopee, Lazada, Hotline/Zalo OA,
X, LinkedIn, Kick và custom platform được script nội bộ tạo. Credential OAuth
của các nền tảng ngoài TikTok chỉ thêm vào
`additional_service_parameter_names.platform-connector-service` sau khi provider
phê duyệt; không tạo giá trị giả để làm task trông như đã tích hợp.

`broadcast_rtmp_allowed_host_suffixes` mặc định rỗng và fail closed. Chỉ thêm
hostname ingest chính xác do tài khoản khách hàng/provider cấp; validation cấm
scheme, path và wildcard. Đây là đường OBS/TikTok Studio dự phòng, không thay thế
quyền LIVE/API mà nền tảng chưa cấp.

Private CA/certificate của data node có thời hạn. Ghi ngày hết hạn vào hệ thống
vận hành và rotate có overlap trước 30 ngày; sau khi đổi SSM certificate phải
thay data node có kiểm soát và force new deployment các service dùng CA.

## 5. Tạo và xác minh data node

Đặt `enable_data_node=true`, vẫn giữ `deploy_services=false`. Tạo plan riêng,
review chỉ các thay đổi data-node rồi mới apply file plan đã duyệt.

Sau apply, lấy `data_node_instance_id` và dùng SSM Run Command/Session Manager;
không mở port 22. Xác minh trên node:

```bash
systemctl is-active docker
mountpoint -q /srv/livento-data
docker ps --format '{{.Names}} {{.Status}}'
docker logs --tail 100 livento-redis
docker logs --tail 100 livento-kafka
docker logs --tail 100 livento-clickhouse
```

Release gate data plane:

- `data.livento.internal` phân giải về private IP của node;
- Redis chỉ nghe TLS 6379, Kafka chỉ nghe SASL_SSL 9094, ClickHouse chỉ nghe TLS
  native 9440; không có listener plaintext;
- Kafka topic chuẩn và topic `.dlq` đã được tạo, auto-create tắt;
- container có `no-new-privileges`, dropped capabilities và persistent volume;
- bootstrap log không chứa secret hoặc PEM private key;
- AWS Backup đã tạo recovery point EBS và một restore drill vào volume tạm đã
  thành công trước khi nhận dữ liệu khách hàng.

Chạy automation ở chế độ dry-run trước. Nó chỉ hiển thị target, phạm vi kiểm tra
và SHA-256 của remote script; không gửi SSM command:

```powershell
.\scripts\production\Test-LiventoDataPlane.ps1 `
  -InstanceId (terraform -chdir=infrastructure/environments/production output -raw data_node_instance_id)
```

Trong change window đã được duyệt, chạy cùng lệnh với `-Apply`. Script từ chối
AWS root, chạy qua `AWS-RunShellScript`, ghi output không chứa secret vào log
group data-node và xóa an toàn mọi file credential tạm. Gate tự động xác minh:

- DNS chỉ trả RFC1918, volume đã mount, container/image/security flags đúng;
- certificate chain, hostname, thời hạn trên 30 ngày và TLS ở 6379/9094/9440;
- Redis authenticated write/read/delete;
- Kafka SASL_SSL produce/consume trên topic `livento.platform.smoke` có retention
  một giờ và được tạo tường minh khi auto-create vẫn tắt;
- ClickHouse password authentication với strict CA verification và `SELECT 1`.

```powershell
.\scripts\production\Test-LiventoDataPlane.ps1 `
  -InstanceId <i-instance-id> -Apply
```

Lưu SSM command ID vào release evidence. Đây là smoke có ghi dữ liệu TTL ngắn,
không chạy ngoài cửa sổ thay đổi và không thay cho restore drill.

Nếu bootstrap lỗi, giữ volume, thu thập log qua SSM/CloudWatch và sửa image hoặc
bootstrap. Không xóa volume để làm lỗi biến mất.

`user_data_replace_on_change=false` là guardrail có chủ ý để một thay đổi script
không tự động thay node đang giữ dữ liệu. Vì vậy cập nhật object bootstrap trong
S3 không chạy lại trên instance hiện hữu. Mọi thay đổi bootstrap phải đi qua một
trong hai đường đã review: SSM Run Command có idempotency, backup và rollback;
hoặc tạo replacement node/version mới, restore/copy dữ liệu, smoke test rồi mới
cut over private DNS. Không sửa trực tiếp production node bằng SSH.

## 6. Database, application role và migration

RDS master secret do AWS quản lý chỉ dùng trong phiên bootstrap giới hạn thời
gian. Từ runner có đường mạng đến RDS:

1. Tạo database/schema và role ứng dụng có quyền tối thiểu.
2. Bắt buộc `sslmode=verify-full`, giới hạn connection và không cho app dùng
   master role. Root Terraform tải regional root bundle từ trust store chính
   thức của AWS, kiểm tra PEM/kích thước rồi lưu public bundle 4.62 KiB trong một
   SSM Advanced String; client ghép bundle này vào trust store và xác minh hostname.
3. Ghi application `DATABASE_URL` vào
   `/livento/prod/shared/DATABASE_URL` bằng prompt/file tạm bảo mật.
4. Chụp snapshot RDS, đợi `available` và ghi snapshot ID vào change record.
5. Chạy migration theo [production cutover runbook](production-cutover.md)
   bằng `Invoke-LiventoMigrations.ps1 -SnapshotConfirmed`.

Không deploy app nếu schema version, tenant isolation hoặc migration contract
test chưa đạt.

Plan phải thể hiện RDS `ca_cert_identifier=rds-ca-rsa2048-g1` (hoặc CA G1 đã
được review) và parameter `/livento/prod/shared/DATABASE_TLS_CA_PEM`. SSM
Advanced parameter này có phí nhỏ nhưng cần thiết vì regional bundle vượt giới
hạn 4 KiB của Standard tier; budget phải tính khoản này.

## 7. Chuẩn bị release 13 process

Release manifest phải chứa đúng các process sau bằng digest
`repository@sha256:<64-hex>`:

```text
auth-service
tenant-service
ai-host-service
stream-service
platform-connector-service
ai-connector-service
realtime-gateway
usage-service
analytics-service
moderation-service
audit-service
customer-service
ai-publisher-agent
```

Image phải có `linux/arm64`, SBOM, scan và attestation. Chỉ
`ai-publisher-agent` chứa FFmpeg; 12 image HTTP không mang media toolchain không
cần thiết. Nếu dùng GHCR/private registry, ECS execution role nhận đúng ARN của
registry credential secret read-only.

Trước khi bật service, yêu cầu LiveKit cung cấp AWS principal ARN và external ID
cho tính năng S3 AssumeRole của Egress. Đặt principal vào biến
`livekit_egress_principal_arn`; đưa external ID qua biến môi trường được bảo vệ
`TF_VAR_livekit_egress_external_id`, không commit vào tfvars. Plan phải tạo đúng
một role `livekit-recording`, trust đúng principal và `sts:ExternalId`, đồng thời
giới hạn object ARN ở `${media_bucket_arn}/recordings/*`. Không chấp nhận IAM
user, access key dài hạn, wildcard bucket hoặc role thiếu external ID.

Đầu tiên đặt `enable_livekit_recording_role=true` trong khi vẫn giữ
`deploy_services=false`, review và apply riêng thay đổi IAM này. Đối chiếu output
`livekit_recording_role_arn` với cấu hình LiveKit Cloud; role có
`prevent_destroy` nên không được tắt biến sau khi onboarding. Chỉ sau khi trust
được xác minh mới bật service. Chạy một rehearsal riêng tư đủ lâu để xác minh
multipart upload, SSE-KMS, manifest, artifact reconciliation và playback; sau
đó kiểm tra CloudTrail cho thấy principal là assumed role này. Nếu tài khoản
LiveKit chưa được bật tính năng AssumeRole, giữ `deploy_services=false`; không
hạ cấp sang static AWS key.

Điền toàn bộ `image_refs`, đặt `deploy_services=true`; root module sẽ fail nếu
thiếu một digest hoặc data plane chưa được bật/xác nhận. Review plan phải xác
nhận 13 task definitions/services, autoscaling CPU/memory, deployment circuit
breaker, non-root UID 65532, read-only root filesystem và secret ARN đúng service.

## 8. Canary backend và observability

Sau khi apply plan service được duyệt:

1. Đợi 13 ECS services steady; không bỏ qua task placement failure trên node
   baseline. Nếu thiếu CPU/memory, load test và tăng capacity/instance class bằng
   plan mới, không tắt guardrail.
2. Xác minh ALB target health và các route `/healthz`, `/readyz`.
3. Xác minh URL rewrite giữ hợp đồng `/api/v1/<service-prefix>/...`.
4. Bật tracing cho một canary service trước; xác minh node-local ADOT nhận OTLP
   tại Docker host bridge và X-Ray không chứa PII/credential.
5. Xác minh CloudWatch application/data/flow logs, ALB access logs, RDS/ALB/EC2
   alarms và AWS Budget. Mở hai dashboard output
   `platform_operations_dashboard_name` và `service_operations_dashboard_name`;
   không chấp nhận dashboard trống sau khi traffic canary chạy.
6. Chạy smoke test database, Redis TLS, Kafka publish/consume/DLQ, ClickHouse TLS,
   S3 upload/download bằng task role và LiveKit/AI Runtime qua adapter.

Email subscription của SNS chỉ hoạt động sau khi người trực vận hành xác nhận
link do AWS gửi. Sau xác nhận, dùng `aws cloudwatch set-alarm-state` trên một
alarm canary đã được change record phê duyệt để kiểm tra cả thông báo ALARM và
OK; không tạo lỗi thật trên production. Ghi message ID, người nhận và thời gian
phản hồi vào bằng chứng release. Ngưỡng connection/freeable-memory chỉ thay đổi
sau load test hoặc baseline production và phải có lý do trong plan review.

Kafka production mặc định fail closed với `SASL_SSL`, TLS 1.2+, server name
`data.livento.internal`, SASL PLAIN bên trong TLS và auto-topic creation tắt.
Không đổi sang `PLAINTEXT`/`SASL_PLAINTEXT` để xử lý sự cố.

## 9. Cloudflare cutover và frontend

Giữ TTL thấp trước cửa sổ cutover. Tạo/cập nhật proxied CNAME `api` đến output
`api_alb_dns_name`, bật `Full (strict)`, managed WAF/rate limit và Request Header
Transform Rule đặt tĩnh `X-Livento-Origin-Verify` cho hostname API. Dùng
Cloudflare Trace để kiểm tra rule; giá trị không xuất hiện ở browser hoặc log.
Chỉ cut over sau khi origin canary đạt. Xác minh:

- gọi ALB qua đường Cloudflare với token đúng thành công; thiếu hoặc sai token
  nhận fixed 404 ngay cả khi nguồn nằm trong dải Cloudflare;
- frontend, OAuth callback và CORS từ toàn bộ `frontend_origins`;
- WebSocket/SSE reconnect sau target drain;
- login, project, 1–4 KOL, comment bridge, OBS/RTMP destination vault, record và
  playback end-to-end;
- Hotline `0965258279` và email `livento495@gmail.com` hiển thị đúng trên web;
- không có key/token/PII trong browser bundle, ALB/app log hoặc telemetry.

Tăng traffic theo từng nấc 5%, 25%, 50%, 100% với error rate, p95, target health,
task restart, DB connections, Kafka lag, data disk, LiveKit/AI latency và chi phí
làm gate. Dừng tăng khi bất kỳ SLO/guardrail nào vượt ngưỡng đã duyệt.

## 10. Rollback và phục hồi

Rollback ứng dụng bằng digest release trước; không dùng tag mutable. Circuit
breaker tự rollback deployment lỗi, nhưng incident commander vẫn phải kiểm tra
schema compatibility và event side effect.

Rollback edge bằng cách chuyển Cloudflare về origin cũ đã xác minh. Không xóa ALB,
RDS, EBS hoặc S3 trong incident. Terraform có deletion protection và
`prevent_destroy`; không tháo guardrail để giảm thời gian xử lý.

Data recovery:

- PostgreSQL: restore snapshot/PITR sang instance mới, kiểm chứng rồi mới đổi DSN;
- data node: restore AWS Backup recovery point sang EBS mới, gắn vào replacement
  node theo runbook, không ghi đè volume gốc;
- S3: phục hồi object version; không xóa version hàng loạt;
- Kafka RF=1: replay event nguồn khi có thể và đối soát idempotency/DLQ;
- ClickHouse: restore snapshot/export hoặc rebuild analytics từ event source.

Sau incident, rotate credential có khả năng lộ, lưu timeline/audit, xác nhận tenant
isolation và chỉ mở lại traffic sau smoke test.

## 11. Bằng chứng bắt buộc cho mỗi release

- reviewed Terraform plan hash và approver;
- release manifest 14 digest, checksum, map `image_refs` của đúng 13 ECS service,
  digest riêng của Platform Admin cho S1, SBOM, scan và attestation;
- cổng Trivy IaC HIGH/CRITICAL đạt; mọi ngoại lệ phải giới hạn theo file, có lý
  do và `expired_at` chưa hết hạn trong `.trivyignore.yaml`;
- migration version và snapshot/recovery point ID;
- readiness, contract, integration và Studio E2E result;
- AI Runtime commit/OpenAPI hash cùng kết quả read-only compatibility probe;
- ALB/ECS/RDS/data-node health snapshot;
- Cloudflare change record và rollback owner;
- ngân sách hiện tại cùng dự báo LiveKit, AI và media egress;
- xác nhận Git status/HEAD của dự án AI không thay đổi.

## 12. Tài liệu chính thức

- [ECS Auto Scaling group capacity providers](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/asg-capacity-providers.html)
- [ECS cluster auto scaling](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/cluster-auto-scaling.html)
- [ECS load balancing và dynamic host ports](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/service-load-balancing.html)
- [ECS Service Connect deployment](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/service-connect-concepts-deploy.html)
- [ALB rule transforms](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/rule-transforms.html)
- [ALB access logs](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/enable-access-logging.html)
- [Apache Kafka Docker security examples](https://github.com/apache/kafka/blob/trunk/docker/examples/README.md)
- [Apache Kafka security model](https://github.com/apache/kafka/blob/trunk/docs/security/security-model.md)
- [AWS RDS TLS và regional CA bundles](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.SSL.html)
- [AWS CloudWatch recommended alarms](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/Best_Practice_Recommended_Alarms_AWS_Services.html)
- [ECS RunningTaskCount và service metrics](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/service_utilization.html)
- [ALB CloudWatch metrics](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/load-balancer-cloudwatch-metrics.html)
- [Amazon SNS encryption key management](https://docs.aws.amazon.com/sns/latest/dg/sns-key-management.html)
- [LiveKit Egress S3Upload và AssumeRole](https://docs.livekit.io/reference/other/egress/api/#s3upload)
- [AWS external ID và confused deputy protection](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_common-scenarios_third-party.html)
- [ClickHouse TLS verification modes](https://clickhouse.com/docs/guides/sre/tls/configuring-tls)
