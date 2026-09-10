# ADR 0006: Tiến hóa nền tảng Livento theo lát cắt, không nhân đôi hạ tầng

- Trạng thái: Chấp nhận
- Ngày: 2026-08-23
- Phạm vi: frontend, control plane, AI adapter, realtime, event, workflow và AWS

## Bối cảnh

Livento đang vận hành một frontend React/Vite/TypeScript, nhiều dịch vụ Go/Chi,
PostgreSQL, Redis, Kafka, ClickHouse, LiveKit và lớp adapter tới AI Runtime
FastAPI nằm trong repository riêng. Yêu cầu sản phẩm mới đề xuất đồng thời
Next.js, NATS JetStream, Temporal, Kubernetes/EKS, ECS, FFmpeg và GStreamer.

Thêm toàn bộ công nghệ song song sẽ tạo hai router frontend, hai event bus, hai
workflow engine và hai orchestrator production. Điều đó làm tăng chi phí, đường
đi lỗi, blast radius và gánh vận hành nhưng chưa tạo thêm giá trị trực tiếp cho
người phát livestream.

Các bất biến:

1. Repository AI là upstream chỉ đọc; Livento chỉ thay đổi adapter/facade của mình.
2. Không công bố capability mà upstream chưa có contract chạy thật.
3. Mọi input người xem phải qua moderation trước AI; mọi output AI phải qua
   grounding/output policy trước TTS.
4. Không chạy hai công nghệ có cùng trách nhiệm trong production nếu chưa có ADR
   thay thế, migration plan và rollback.
5. Chuyển đổi frontend không được làm mất workflow Studio, accessibility,
   responsive layout hoặc khả năng rollback.

## Quyết định

### 1. Frontend: chuyển sang Next.js bằng strangler migration

Next.js App Router là đích đến cho web mới, nhưng không đổi Vite thành Next bằng
một lần rewrite. Tiến trình:

1. Khóa contract API/route và tạo package design tokens/components dùng chung.
2. Dựng Next shell cho marketing, auth và project launcher.
3. Chuyển từng route độc lập; Studio realtime được chuyển cuối cùng sau khi đạt
   parity về LiveKit, recorder, reconnect, mobile và browser automation.
4. Dùng deployment ID, reverse proxy và cache coordination khi self-host nhiều
   instance theo hướng dẫn chính thức của Next.js.
5. Giữ Vite artifact làm rollback cho tới khi toàn bộ parity gate đạt.

Contract thực thi cho bước 1 nằm tại
[`../Livento-Web/packages/contracts`](../../../Livento-Web/packages/contracts) và được mô tả trong
[`frontend-strangler-contract.md`](../../../Livento-Web/docs/architecture/frontend-strangler-contract.md).
Vite hiện tại và Next shadow tại [`../Livento-Web/apps/site`](../../../Livento-Web/apps/site) dùng
chung package này. Shadow đã hoàn thành trang chủ, auth và project launcher;
route Studio realtime vẫn là wave cuối. Không thay đổi traffic production cho
tới khi route-level canary, observability và rollback rehearsal được chứng minh.

Toolkit có trách nhiệm rõ ràng:

- TanStack Query: server state, cache, retry và invalidation.
- Zustand: trạng thái UI tạm thời của Studio; không sao chép server state.
- React Hook Form + schema validation: form nghiệp vụ.
- Next Router: navigation; không duy trì thêm custom router mới.
- Framer Motion: transition có ý nghĩa; tôn trọng `prefers-reduced-motion`.
- Tailwind + shadcn/ui: chỉ áp dụng trong design system mới, không trộn một nửa
  vào CSS cũ trên cùng component.
- Sentry: error/performance telemetry đã lọc PII.

Không cài toàn bộ thư viện chỉ để “có sẵn”. Mỗi dependency cần owner, use case,
bundle budget, security review và test.

### 2. Backend và AI boundary

- Giữ Go + Chi cho control plane đa tenant, webhook, billing, session, platform
  connector và orchestration latency thấp.
- AI Runtime tiếp tục là Python/FastAPI upstream riêng. Livento sở hữu typed
  client, contract test, tenant mapping, retry/idempotency và capability matrix.
- Không proxy raw endpoint upstream ra browser. Endpoint global hoặc không có
  tenant namespace chỉ dành cho operator, hoặc bị khóa cho tới khi có boundary
  an toàn.
- Capability absent phải fail-fast trước khi tạo record `queued` hoặc trừ ngân
  sách. Không giả lập success rồi thất bại nền.

### 3. Realtime và media

- LiveKit/WebRTC là media plane realtime và token phải ngắn hạn, scoped theo room.
- LiveKit Egress chịu trách nhiệm composition/recording/RTMP khi đáp ứng use case.
- FFmpeg dùng cho probe, normalize, transcode và job offline có giới hạn tài
  nguyên. Chỉ media-worker image chứa FFmpeg.
- GStreamer chỉ được thêm khi có pipeline realtime custom đã đo được rằng LiveKit
  Egress + FFmpeg không đáp ứng latency/codec/graph. Không thêm vào control-plane
  image.
- OBS/TikTok Studio là encoder option, không phải comment source. OBS Browser
  Source dùng token opaque có expire/revoke; OBS WebSocket chỉ kết nối localhost
  và bắt buộc password.

### 4. Event và workflow

- Kafka hiện là event backbone và được giữ. Trước khi thêm feature mới phải bổ
  sung `acks=all`, topic provisioning, TLS/SASL, retry/DLQ, replay audit và trace
  context.
- Không thêm NATS/JetStream song song. Muốn thay Kafka cần ADR riêng, benchmark,
  dual-read có thời hạn và kế hoạch xóa Kafka rõ ràng.
- Scheduler/state machine hiện tại được giữ cho workflow ngắn.
- Temporal chỉ được thử nghiệm trên đúng một saga dài có durable sleep, retry qua
  nhiều service và compensation mà scheduler hiện tại không đáp ứng. Pilot phải
  chứng minh giảm lỗi vận hành trước khi mở rộng; không điều phối cùng một workflow
  bằng cả hai engine.

### 5. AWS và orchestrator

- Giữ quyết định production MVP ECS trong ADR 0003 cho tới khi có quyết định thay
  thế dựa trên capacity, ngân sách và đội vận hành.
- Kubernetes manifests là growth/reference path và môi trường kiểm chứng; không
  provision EKS đồng thời với ECS cho cùng production workload.
- Nếu mục tiêu chính thức chuyển sang EKS, ADR thay thế phải chốt ít nhất: target
  concurrent streams, SLO, region, RTO/RPO, ngân sách tháng, on-call và data
  residency. Sau đó Terraform chỉ tạo một orchestrator.
- Terraform triển khai theo thứ tự bootstrap remote state/OIDC, foundation,
  staging, rồi production. [ADR 0007](0007-canonical-terraform-environment-root.md)
  giữ một canonical root nhưng tách backend state, credentials và secret hierarchy;
  không đưa secret value vào source hoặc example tfvars.
- Mỗi service có IAM role và secret path riêng; image deploy bằng digest.

### 6. Observability và release

- Tạo một OpenTelemetry bootstrap chung và ADOT/OTel Collector; gắn
  `service.name`, version, environment, tenant-safe trace context.
- Trace đầu tiên bắt buộc đi xuyên suốt comment ingress → moderation → Kafka → AI
  connector → realtime delivery.
- Log không chứa token, OAuth code, stream key, raw signed URL, nội dung PII hoặc
  query string nhạy cảm.
- Release artifact phải qua CI, vulnerability scan, SBOM, provenance/signature,
  staging migration, smoke/load test, canary và rollback gate.

## UX operating model

Studio dùng progressive disclosure theo hành trình:

1. Mở dự án cũ hoặc tạo phiên mới.
2. Chọn 1–4 KOL AI.
3. Thêm sản phẩm, background, video và audio.
4. Duyệt kịch bản/composition tự động.
5. Kết nối đích phát hoặc OBS/TikTok Studio.
6. Kiểm tra camera/voice/comment bridge.
7. On Air với một màn hình điều hành, moderation rail và nút dừng AI rõ ràng.

Animation chỉ hỗ trợ định hướng, trạng thái, phản hồi và cảm giác thương hiệu.
Không làm mọi phần tử chuyển động liên tục vì gây phân tán, hao pin/GPU, giảm khả
năng đọc và ảnh hưởng người nhạy cảm với chuyển động.

## Trigger thay đổi quyết định

Đánh giá ADR mới khi một trong các điều kiện xảy ra:

- ECS không đáp ứng deployment/isolation hoặc đội đã có năng lực EKS 24/7.
- Kafka cost/latency/operations vượt ngưỡng đã đo và JetStream có benchmark tốt hơn.
- Workflow có saga dài gây incident mà scheduler không thể phục hồi đúng.
- Vite Studio đã đạt parity trong Next qua E2E, load và rollback rehearsal.
- GStreamer giải quyết một media requirement có benchmark mà LiveKit/FFmpeg không đạt.

## Hệ quả

- Hệ thống tiến hóa được mà không làm gián đoạn Studio hiện tại.
- Chi phí và rủi ro supply-chain thấp hơn việc cài mọi toolkit cùng lúc.
- Một số công nghệ được yêu cầu sẽ ở trạng thái “có điều kiện”, không phải bị bỏ
  vĩnh viễn.
- Cần duy trì contract tests và migration gates nghiêm ngặt trong giai đoạn Vite
  và Next cùng tồn tại.

## Nguồn chính thức

- [Next.js self-hosting](https://nextjs.org/docs/app/guides/self-hosting)
- [Next.js Content Security Policy](https://nextjs.org/docs/app/guides/content-security-policy)
- [AWS SaaS Lens](https://docs.aws.amazon.com/wellarchitected/latest/saas-lens/saas-lens.html)
- [OpenTelemetry Collector on Kubernetes](https://opentelemetry.io/docs/collector/install/kubernetes/)
- [NATS JetStream concepts](https://docs.nats.io/concepts/jetstream)
- [Temporal production deployment](https://docs.temporal.io/production-deployment)
- [LiveKit Egress](https://docs.livekit.io/transport/media/ingress-egress/egress/)
