# OpenTelemetry cho Livento

Ngày cập nhật: 2026-08-24

## Trạng thái triển khai

`pkg/observability` cung cấp bootstrap OTLP/HTTP dùng chung và được khởi tạo bởi
toàn bộ 13 runtime process: 12 HTTP service cùng `ai-publisher-agent`. HTTP được
instrument tại final handler đúng một lần; shared event bus inject/extract W3C
Trace Context qua Kafka headers, vì vậy trace có thể nối request, moderation,
AI, usage và realtime consumer qua nhiều service.

Tracing tắt mặc định. Khi bật, service fail-fast nếu cờ boolean, protocol,
endpoint hoặc sample ratio không hợp lệ. `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`
được ưu tiên trước endpoint chung. Endpoint chung tự nối `/v1/traces` theo đặc
tả OTLP/HTTP; endpoint riêng cho traces phải là URL hoàn chỉnh. Shutdown có tối
đa 5 giây để flush; service không treo vô hạn vì telemetry.

Không truyền OpenTelemetry Baggage tới provider ngoài. Global propagator chỉ dùng
W3C Trace Context để tránh rò tenant/user metadata qua header bên thứ ba.

## Cấu hình

```dotenv
OTEL_TRACING_ENABLED=true
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_COMPRESSION=gzip
OTEL_TRACE_SAMPLE_RATIO=0.1
OTEL_DEPLOYMENT_ENVIRONMENT=staging
OTEL_SERVICE_VERSION=git-sha-or-release
```

Nếu backend yêu cầu header xác thực, lưu `OTEL_EXPORTER_OTLP_HEADERS` trong secret
manager; không commit vào `.env.example`, ConfigMap hoặc biến `VITE_*`. Endpoint
không được chứa userinfo, query token hoặc fragment.

## Chính sách production

- SDK gửi tới OpenTelemetry Collector, không gửi trực tiếp từ mỗi service tới
  nhiều vendor.
- Sampling mặc định 10%; incident có thể tăng tạm thời theo change window.
- Không gắn comment, script, access token, stream key, email hoặc số điện thoại vào
  span attribute.
- Collector phải có memory limiter và batch processor. Backend hỗ trợ phải bật
  retry queue; exporter không hỗ trợ queue phải có canary, alert và capacity dự phòng.
- Alert exporter failure/drop rate; tracing không thay thế business metrics hoặc
  audit log bất biến.
- Shutdown có tối đa 5 giây để flush; service không treo vô hạn vì telemetry.

## Local: Collector, Tempo và Grafana

Stack local độc lập nằm tại `deployments/observability`. Nó dùng image đã pin,
chỉ publish cổng lên `127.0.0.1`, xóa các attribute nhạy cảm phổ biến và giữ
queue trên volume. Đây là môi trường phát triển, không phải Tempo production.

Tạo network bằng Compose chính rồi bật stack:

```powershell
docker compose --env-file .env.example up -d postgres redis kafka
docker compose `
  --env-file deployments/observability/.env.example `
  --file deployments/observability/compose.yaml `
  up -d
```

Đối với backend chạy trong Compose chính:

```dotenv
OTEL_TRACING_ENABLED=true
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318
OTEL_TRACE_SAMPLE_RATIO=1
```

Đối với backend chạy trực tiếp trên máy, dùng
`http://127.0.0.1:4318`. Kiểm tra Collector tại
`http://127.0.0.1:13133`, sau đó mở Grafana tại
`http://127.0.0.1:3001` và chọn datasource `Livento Tempo`.

Không tái sử dụng mật khẩu Grafana local ở staging/production. Dừng stack mà
không xóa dữ liệu bằng `docker compose ... down`; chỉ thêm `--volumes` khi chủ
sở hữu chủ động muốn xóa trace local.

## AWS X-Ray trên Kubernetes

`deployments/k8s-overlays/aws-observability` thêm hai ADOT Collector, PDB,
memory limiter, batch processor và exporter AWS X-Ray; overlay đồng thời bật
OTLP/HTTP cho các service. Collector dùng image ADOT đã pin và không có public
Service.

Trước khi apply:

1. Tạo IAM role dành riêng cho ServiceAccount `livento-otel-collector` với tối
   thiểu `xray:PutTraceSegments` và `xray:PutTelemetryRecords`.
2. Gắn role bằng EKS Pod Identity hoặc IRSA; không đặt AWS access key trong
   ConfigMap/Secret Kubernetes.
3. Kiểm tra `AWS_REGION` trong ConfigMap `livento-observability`.
4. Render và review image digest, namespace, quota và network policy:

```powershell
kubectl kustomize deployments/k8s-overlays/aws-observability
```

5. Apply canary, kiểm tra cả hai pod ready và X-Ray nhận trace trước khi tăng
   sample ratio. Repository chỉ cung cấp manifest; không tự provision hay phát
   sinh chi phí AWS.

Nếu exporter lỗi, đặt `OTEL_TRACING_ENABLED=false` cho ứng dụng trước; điều tra
IAM/network rồi mới tắt Collector. Không tăng sample ratio để chữa lỗi mất kết
nối. ADOT `awsxray` v0.49.0 không nhận cấu hình `sending_queue` hoặc
`retry_on_failure`; manifest không khai báo giả hai option này. Bù lại, Collector
chạy hai replica, ứng dụng có OTLP retry trong SDK và rollout bắt buộc canary.

## AWS X-Ray trên ECS

Kiến trúc production MVP của Livento dùng ECS. Hai artifact có thể tái sử dụng
nằm trong `deployments/observability/aws`:

- `ecs-collector.xray.yaml`: pipeline OTLP/HTTP có memory limit, privacy filter,
  batch processor và AWS X-Ray exporter;
- `ecs-adot-sidecar.container-definition.json`: container definition ADOT đã pin,
  read-only root filesystem và lấy cấu hình từ SSM Parameter Store.

Publish cấu hình bằng identity không phải root. Lệnh mặc định chỉ dry-run:

```powershell
.\scripts\production\Publish-LiventoObservabilityConfig.ps1
.\scripts\production\Publish-LiventoObservabilityConfig.ps1 -Apply
```

Khi ghép sidecar vào từng task definition:

1. Không publish cổng 4318 qua security group hoặc load balancer.
2. Đặt app container dùng
   `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318`, protocol
   `http/protobuf`, environment `production` và service version là Git SHA.
3. Execution role chỉ được đọc đúng parameter
   `/livento/prod/shared/OTEL_COLLECTOR_CONFIG`; task role bật
   `enable_xray_write=true` để chỉ có hai quyền ghi X-Ray cần thiết.
4. Tạo log group `/livento/prod/otel-collector` với retention/KMS trước khi đăng
   ký task definition. Thay region trong fragment nếu quyết định kiến trúc đổi.
5. Đăng ký revision mới bằng image application đã pin digest, canary một service
   rồi mới rollout. Sidecar không chứa AWS access key và dùng task role.

`AOT_CONFIG_CONTENT` là cấu hình, không phải credential. Không đưa credential vào
file YAML; nếu exporter khác cần token, dùng Secrets Manager/SSM SecureString và
biến môi trường thay thế `${env:NAME}`.

## Rollout

1. Deploy Collector và kiểm tra health endpoint trong private network.
2. Cấu hình secret header nếu có, giữ `OTEL_TRACING_ENABLED=false`.
3. Canary một platform connector, đặt ratio 0.01 và kiểm tra cardinality/PII.
4. Tăng lên 0.1 sau khi backend ổn định.
5. Xác minh đủ service.name cho mọi runtime process.
6. Xác minh trace liên service trên Kafka trước khi dùng chỉ số
   comment-to-AI latency làm SLO vận hành.

## Hồ sơ giọng TTS

Sau migration `000031`, readiness của `ai-connector-service` bao gồm sweep của
voice-profile reconciler. Endpoint nội bộ
`/internal/v1/tts-voice-reconciliation/status` yêu cầu
`X-Livento-Internal-Secret` và chỉ trả aggregate count; không trả tenant, Livento
profile ID hoặc provider ID.

- Alert khi readiness fail quá hai chu kỳ reconcile.
- Alert mức cao khi `operator_review` tăng; đây là clone có provider outcome chưa
  xác định và không được auto retry.
- Dashboard lấy `pending`, `retry_wait`, `operator_review`, `failed` và
  `completed` từ status aggregate. Nếu bổ sung metric exporter, không gắn display
  name, audio hash, Livento/profile ID hoặc tenant vào metric label.
- Log reconciler chỉ chứa error code/cardinality thấp. Điều tra tenant/profile
  diễn ra qua audit-access workflow riêng, không qua dashboard công khai.

## Giới hạn hiện tại

- Tempo trong Compose là single-node local với retention 24 giờ, không phải HA.
- AWS overlay cần IAM role/Pod Identity do chủ tài khoản cấp trước khi apply.
- Outbound HTTP instrumentation hiện có cho YouTube client; các provider client
  khác cần tiếp tục được bọc khi adapter tương ứng được bật production.
- Trace không thay thế metrics, immutable audit log, synthetic test hoặc alert.

## Tài liệu chính thức

- [OpenTelemetry Go exporters](https://opentelemetry.io/docs/languages/go/exporters/)
- [OTLP exporter configuration](https://opentelemetry.io/docs/languages/sdk-configuration/otlp-exporter/)
- [OpenTelemetry Protocol exporter specification](https://opentelemetry.io/docs/specs/otel/protocol/exporter/)
- [OpenTelemetry Collector configuration](https://opentelemetry.io/docs/collector/configuration/)
- [Grafana Tempo with OpenTelemetry Collector](https://grafana.com/docs/tempo/latest/set-up-for-tracing/instrument-send/set-up-collector/otel-collector/)
- [AWS X-Ray exporter for ADOT Collector](https://aws-otel.github.io/docs/getting-started/x-ray/)
- [ADOT Collector sidecar trên Amazon ECS](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/trace-data-containerdefinitions.html)
- [Cấu hình ADOT ECS qua SSM Parameter Store](https://aws-otel.github.io/docs/setup/ecs/config-through-ssm/)
