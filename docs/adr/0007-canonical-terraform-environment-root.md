# ADR 0007: Một Terraform root chuẩn với state tách biệt theo môi trường

- Trạng thái: Chấp nhận
- Ngày: 2026-08-24
- Phạm vi: AWS staging và production

## Bối cảnh

Livento đã có root `infrastructure/environments/production` chứa composition của foundation, secure data node và 13 ECS processes. Tạo một bản sao thư mục này cho staging sẽ nhân đôi logic routing, IAM, alarms, secret mappings và release guards. Hai bản sao sẽ drift, trong khi chuyển ngay toàn bộ root hiện hữu thành một module lồng mới có thể đổi Terraform resource addresses và tạo kế hoạch thay thế production ngoài ý muốn.

Staging phải có state, credentials, DNS, certificate, CIDR, secrets, budgets và quyền truy cập độc lập. Terraform CLI workspaces không phù hợp với deployment cần credentials và access controls tách biệt. S3 backend hỗ trợ key riêng, native lockfile và IAM theo object path; versioning cho phép phục hồi state khi có lỗi vận hành.

## Quyết định

1. Dùng `infrastructure/environments/production` làm canonical root cho cả `production` và `staging` trong giai đoạn hiện tại. Tên thư mục được giữ để không đổi resource address của production.
2. Biến `deployment_environment` chỉ nhận `production` hoặc `staging` và điều khiển resource names, tags, telemetry cùng SSM hierarchy.
3. Production giữ SSM compatibility prefix `/livento/prod`; staging dùng `/livento/staging`. Không có secret value trong Terraform source hoặc example tfvars.
4. Production và staging dùng backend partial configuration riêng:
   - `livento/production/core.tfstate`
   - `livento/staging/core.tfstate`
5. Không dùng Terraform CLI workspaces. Mỗi môi trường dùng `TF_DATA_DIR` riêng và `terraform init -reconfigure -backend-config=...` để cache backend không bị lẫn.
6. Staging giữ `APP_ENV=production` để kích hoạt toàn bộ cơ chế fail-closed. `OTEL_DEPLOYMENT_ENVIRONMENT=staging` vẫn phân biệt log/trace/metric.
7. Public URL checks chặn staging tái sử dụng hostname/origin production. CIDR staging không chồng lấn production. Target group staging có environment trong tên, còn production giữ naming cũ để tránh replacement.
8. Apply chỉ được thực hiện bằng release role không phải AWS root, sau plan review và phê duyệt chi phí. Plan đầu tiên giữ data node/services/recording role tắt; mỗi lớp được bật bằng plan riêng khi prerequisites đạt.

## Hệ quả

- Một nguồn composition duy nhất nên sửa routing, IAM, alarms và secrets có hiệu lực đồng bộ ở cả hai môi trường.
- State và quyền truy cập vẫn tách riêng; production có thể có IAM policy nghiêm hơn theo S3 object key.
- Operator phải chọn đúng backend/tfvars và data directory. Runbook cùng contract tests fail-closed giảm rủi ro nhưng không thay thế peer review.
- Tên thư mục `production` không còn mô tả đầy đủ chức năng. Đây là trade-off tạm thời để bảo toàn resource addresses.
- Nếu sau này cần nhiều account/region hoặc nhiều ephemeral environments, sẽ refactor composition thành shared module qua `moved` blocks/state migration được duyệt, không copy-paste root.

## Phương án bị loại

### Sao chép root thành thư mục staging

Loại vì tạo hai nguồn logic và drift bảo mật/vận hành.

### Terraform CLI workspaces

Loại vì staging/production cần credentials và access controls riêng; việc chuyển workspace thủ công cũng dễ plan nhầm môi trường.

### Refactor ngay thành nested shared module

Chưa chọn vì thay đổi module address của mọi resource hiện hữu. Chỉ thực hiện sau inventory state, `moved` blocks, plan không replacement và rehearsal rollback.

## Kiểm chứng và rollback

- Contract tests kiểm tra state keys khác nhau, SSM paths động, public boundary, APP_ENV fail-closed và target group không va chạm.
- CI chạy `terraform fmt`, `init -backend=false`, `validate` và IaC security scan trên canonical root.
- Trước apply, plan staging phải không chứa update/replace/destroy đối với production và không có `/livento/prod` trong staging values.
- Rollback application bằng image digest/manifest trước; thay đổi foundation dùng plan đảo ngược đã review. Không dùng `terraform destroy` như rollback thông thường.

## Nguồn chính thức

- [Terraform S3 backend và native state locking](https://developer.hashicorp.com/terraform/language/backend/s3)
- [Terraform CLI workspaces và giới hạn với credentials/access controls tách biệt](https://developer.hashicorp.com/terraform/language/state/workspaces)
- [Terraform backend configuration và yêu cầu reinitialize khi đổi backend](https://developer.hashicorp.com/terraform/language/backend)
