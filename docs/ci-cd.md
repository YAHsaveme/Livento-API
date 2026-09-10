# CI/CD Livento-API

Nguồn thực thi là [CI](../.github/workflows/ci.yml), [CD](../.github/workflows/cd.yml) và [Terraform staging plan](../.github/workflows/terraform-staging-plan.yml). Tài liệu này được đối chiếu với source ngày 2026-09-07; workflow có trong repository không có nghĩa đã chạy thành công trên GitHub của tổ chức.

## Kiểm tra thay đổi

CI chạy khi PR/push vào `main` hoặc dispatch thủ công. Các job kiểm tra format/tidy module, structure, hợp đồng AI, test race/vet/vulnerability theo module; build binary và container; probe plan; Compose/observability; render Kubernetes/KEDA; Terraform format/validate/mock tests và chính sách IaC. Đọc workflow để biết matrix/phiên bản tool đã pin và điều kiện chính xác; không coi kiểm tra tĩnh là deployment thật.

Gate local trên Windows: `./scripts/Test-Repository.ps1`, thêm `-Race` khi toolchain hỗ trợ. Binary kiểm chứng nằm trong `build/verification/`; artifact CI nằm trong `build/` và được upload với thời gian lưu đã khai báo. Web có workflow độc lập ở repository Livento-Web.

## Image và kế hoạch triển khai

CD có job quét image trước khi publish và matrix service riêng; image dùng commit/version để truy vết. Các trigger/path, quyền packages và cấu hình provenance/SBOM nằm trong workflow. Việc publish image không tự chứng minh migration dữ liệu, cutover hoặc canary thành công.

Repository đã có Terraform cho AWS, Kubernetes overlays, Compose và automation vận hành. Vì vậy mô tả cũ rằng chưa có đích runtime không còn đúng. Workflow staging được dispatch với xác nhận `PLAN-STAGING`, dùng protected environment/OIDC để tạo kế hoạch; không phải lệnh tự động apply production. Xem [AWS staging](runbooks/aws-staging.md), [bootstrap](runbooks/aws-terraform-bootstrap.md) và [cutover](runbooks/production-cutover.md).

## Việc quản trị cần xác nhận trên hệ thống thật

Gán CODEOWNERS cho đội có quyền, bật required reviews/checks trong ruleset, cấu hình environments/secret/OIDC đúng tài khoản và chính sách publish. Giữ digest của image frontend/backend/AI tương thích; review migration, khôi phục dữ liệu và rollback trước phát hành. SLO, tải thật, backup restore và canary AI/GPU/LiveKit/kênh bán hàng phải có bằng chứng riêng. Xem báo cáo rà soát (bằng chứng nội bộ, lưu riêng).
