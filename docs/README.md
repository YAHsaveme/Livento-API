# Chỉ mục tài liệu Livento-API

Đọc [README](../README.md) để chạy dự án và [CONTRIBUTING](../CONTRIBUTING.md) để chọn nơi đặt mã. Các báo cáo migration/evidence là bằng chứng theo thời điểm, không thay thế trạng thái vận hành hiện tại.

## adr

- [ADR 0001: Chiến lược autoscaling cho LIVENTO](adr/0001-autoscaling-strategy.md)
- [ADR 0002: Budget Policy Downgrade and Lock](adr/0002-budget-policy-governance.md)
- [ADR 0003: Kiến trúc AWS MVP tối ưu chi phí](adr/0003-cost-optimized-aws-mvp.md)
- [ADR 0004: Livento làm control plane cho AI livestream runtime](adr/0004-ai-runtime-control-plane-adapter.md)
- [ADR 0005: LiveAvatar LITE là renderer do Livento điều phối](adr/0005-liveavatar-lite-renderer.md)
- [ADR 0006: Tiến hóa nền tảng Livento theo lát cắt, không nhân đôi hạ tầng](adr/0006-platform-evolution-and-technology-adoption.md)
- [ADR 0007: Một Terraform root chuẩn với state tách biệt theo môi trường](adr/0007-canonical-terraform-environment-root.md)
- [ADR 0008: ClickHouse analytics projection](adr/0008-clickhouse-analytics-projection.md)

## architecture

- [Kế hoạch tích hợp Facebook — ưu tiên hiện tại](architecture/facebook-platform-integration-plan.vi.md)
- [Lộ trình thực thi và tiêu chí nghiệm thu Facebook](architecture/facebook-delivery-roadmap.vi.md)
- [Skill và CLI local đã cài, kiểm chứng 22/09/2026](architecture/local-toolchain-2026-09-22.vi.md)
- [Hồ sơ nguồn Facebook và upstream ngày 21/09/2026](architecture/source-review-2026-09-21.vi.md)
- [Nguồn skill bổ sung và kết quả cập nhật 21/09/2026](architecture/skill-source-review-2026-09-21.vi.md)
- [Notification Platform: hợp đồng, capacity và backlog](architecture/notification-platform-plan.vi.md)
- [Kế hoạch tích hợp TikTok và đa nền tảng](architecture/tiktok-platform-integration-plan.vi.md)

- [Danh mục hợp đồng AI](architecture/ai-operation-inventory.md)
- [Ma trận tích hợp AI Runtime](architecture/ai-runtime-capability-matrix.md)
- [Livento và AI Livestream Runtime](architecture/ai-runtime-integration.md)
- [Capacity va resilience cho LIVENTO](architecture/capacity-and-resilience.md)
- [Comment Bridge đa nền tảng và OBS/TikTok Studio](architecture/comment-bridge-and-obs.md)
- [Customer support and billing boundary](architecture/customer-support-billing.md)
- [Kien truc production LIVENTO](architecture/livestream-production-overview.md)
- [Kiến trúc Professional Live Studio](architecture/professional-live-studio.md)
- [Kiến trúc Livento sau phân tách](architecture/repository-boundaries.md)
- [Nghiên cứu và quyết định áp dụng](architecture/research-decisions.md)
- [Danh mục service và quy tắc mở rộng](architecture/service-catalog.md)
- [Giới hạn lưu lượng dùng chung của Livento](architecture/shared-rate-limiting.md)

## Tổng quan

- [CI/CD Livento-API](ci-cd.md)
- [LIVENTO commercial plans and entitlements](commercial-plans-and-entitlements.md)
- [Deploy Vercel Frontend With Nginx Backend](deploy-vercel-nginx.md)
- [Livento Backend-AI Integration SRS](livento-backend-ai-srs.md)
- [Kết nối các kênh bán hàng và livestream với LIVENTO](social-platform-onboarding.vi.md)
- [LIVENTO TikTok App Review Submission Kit](tiktok-app-review-submission-kit.md)

## runbooks

- [TikTok webhook recovery](runbooks/tiktok-webhook-recovery.md)
- [TikTok publication ledger](runbooks/tiktok-publication-ledger.md)
- [TikTok Display API](runbooks/tiktok-display-api.md)

- [AI Product And Viewer Context](runbooks/ai-product-user-context.md)
- [AI Runtime Integration Runbook](runbooks/ai-runtime-integration.md)
- [Analytics Query APIs: Viewer Count, Latency, Cost](runbooks/analytics-query-apis.md)
- [LIVENTO Autoscaling Runbook](runbooks/autoscaling.md)
- [LIVENTO AWS MVP Cost-Optimized Runbook](runbooks/aws-mvp-cost-optimized.md)
- [Runbook nền tảng AWS production Livento](runbooks/aws-production-platform.md)
- [Livento AWS staging runbook](runbooks/aws-staging.md)
- [Bootstrap AWS và Terraform cho Livento](runbooks/aws-terraform-bootstrap.md)
- [budget-policy](runbooks/budget-policy.md)
- [LIVENTO ClickHouse Analytics Runbook](runbooks/clickhouse-analytics.md)
- [LIVENTO Comment Relay Canary And Load Gate](runbooks/comment-relay-canary.md)
- [Production setup: contact, AI support and payments](runbooks/customer-commerce-setup.md)
- [Cập nhật dependency và GitHub Actions an toàn](runbooks/dependency-and-action-updates.md)
- [Vận hành Facebook Live Comments](runbooks/facebook-live-comments.md)
- [Chuẩn bị Meta App và Page thử nghiệm](runbooks/facebook-app-page-setup-vi.md)
- [Nghiệm thu Facebook Live có kiểm soát (P0-FB-011)](runbooks/facebook-controlled-live-acceptance.md)
- [Livento free-preview deployment runbook](runbooks/free-preview-deployment.md)
- [LiveAvatar LITE + Sandbox Runbook](runbooks/liveavatar-lite-integration.md)
- [Livestream incident playbook](runbooks/livestream-incident-playbook.md)
- [LIVENTO Multi-Platform Integration Hub](runbooks/multi-platform-integrations.md)
- [OpenTelemetry cho Livento](runbooks/observability.md)
- [Platform Adapter Router Runbook](runbooks/platform-adapter-router.md)
- [LIVENTO Production Cutover Runbook](runbooks/production-cutover.md)
- [Vận hành AI qua Livento](runbooks/runtime-operations.md)
- [LIVENTO Studio Production E2E Gate](runbooks/studio-production-e2e.md)
- [System email (transactional)](runbooks/system-email.md)
- [TikTok Integration Runbook](runbooks/tiktok-livestream-integration.md)
- [TikTok Shop seller authorization](runbooks/tiktok-shop-authorization.md)
- [First-party Web Traffic Analytics](runbooks/web-traffic-analytics.md)
- [Quản trị người dùng và quyền workspace](runbooks/workspace-access.md)
- [Vận hành YouTube Live Comments](runbooks/youtube-live-comments.md)

## Hợp đồng máy đọc được

- [OpenAPI Livento chuẩn](openapi/livento-local.openapi.yaml)
- [AI integration](openapi/ai-runtime-integration.openapi.yaml), [runtime operations](openapi/runtime-operations.openapi.yaml), [LiveAvatar](openapi/liveavatar-integration.openapi.yaml), [customer](openapi/customer.openapi.yaml)
- [Provenance bốn snapshot AI](openapi/upstream/provenance.json), [ma trận tương thích runtime](architecture/ai-runtime-compatibility.json)

## Tài liệu nội bộ

Báo cáo bảo mật, biên bản kiểm chứng/migration và dữ liệu của môi trường thật được lưu ngoài Git. Liên hệ người phụ trách repository khi cần truy cập theo quyền; không đưa secret hoặc bằng chứng nhạy cảm vào issue/PR.
