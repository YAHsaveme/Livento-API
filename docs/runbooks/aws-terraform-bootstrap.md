# Bootstrap AWS và Terraform cho Livento

Ngày cập nhật: 2026-08-27

## Phạm vi an toàn của lát cắt này

Lát cắt tạo nền móng dùng chung, chưa provision VPC, ECS/EKS hoặc RDS:

- bucket S3 private, versioned, SSE-KMS và `prevent_destroy` cho Terraform state;
- native S3 lockfile, không tạo DynamoDB locking mới;
- GitHub Actions OIDC chỉ tin đúng repository và protected Environment; role và
  quyền state được tách riêng cho `production` và `staging`;
- role Terraform không tự nhận `AdministratorAccess`; chỉ gắn customer-managed
  policy đã review;
- module ECS tách task execution role khỏi application task role.

Region không bị hard-code trong HCL. Chọn Seoul hoặc Singapore qua `aws_region`
sau khi quyết định latency, chi phí, data residency và dịch vụ sẵn có.

## 1. Bootstrap state bằng identity quản trị tạm thời

State bucket không thể tự quản lý state đầu tiên của chính nó. Stack nhỏ tại
`infrastructure/bootstrap/state` dùng local state trong lần bootstrap; file state
này phải được mã hóa, backup giới hạn quyền và không commit Git.

```powershell
Copy-Item infrastructure/bootstrap/state/terraform.tfvars.example `
  infrastructure/bootstrap/state/terraform.tfvars
terraform -chdir=infrastructure/bootstrap/state init
terraform -chdir=infrastructure/bootstrap/state plan -out=tfplan
terraform -chdir=infrastructure/bootstrap/state apply tfplan
terraform -chdir=infrastructure/bootstrap/state output
```

Dùng IAM Identity Center/deployment role, không dùng AWS root và không dùng access
key dài hạn. Lưu local bootstrap state vào kho mã hóa/break-glass đã kiểm soát.

## 2. Tạo GitHub OIDC và role Terraform

1. Tạo GitHub Environment `production`.
2. Bật required reviewers, giới hạn deployment branch/tag và cấm tự approve.
3. Nếu account đã có provider `token.actions.githubusercontent.com`, đặt
   `create_github_oidc_provider=false` và truyền ARN hiện có.
4. Điền backend/variables từ output bước 1.

```powershell
Copy-Item infrastructure/bootstrap/identity/backend.hcl.example `
  infrastructure/bootstrap/identity/backend.hcl
Copy-Item infrastructure/bootstrap/identity/terraform.tfvars.example `
  infrastructure/bootstrap/identity/terraform.tfvars
terraform -chdir=infrastructure/bootstrap/identity init `
  -backend-config=backend.hcl
terraform -chdir=infrastructure/bootstrap/identity plan -out=tfplan
terraform -chdir=infrastructure/bootstrap/identity apply tfplan
```

Trust policy dùng exact immutable subject
`repo:<owner>@<owner-id>/<repo>@<repo-id>:environment:production` và audience
`sts.amazonaws.com`. Lấy hai ID số bất biến từ GitHub OIDC settings/API preview,
điền `github_owner_id` và `github_repository_id`, rồi xác nhận preview khớp tuyệt
đối trước plan. Không quay lại subject chỉ có tên: repository tạo mới/đổi tên từ
15/07/2026 mặc định phát claim mới và tên tái sử dụng không được trở thành trust
identity.
Không dùng wildcard organization/repository. Lưu output role ARN thành repository
variable `AWS_TERRAFORM_ROLE_ARN`; workflow phải có `id-token: write` chỉ ở job
cần assume role.

Role production chỉ được truy cập prefix `livento/production/`. Khi gắn bất kỳ
deployment policy nào, `permissions_boundary_arn` là bắt buộc; không dùng
`AdministratorAccess`.

## 2.1. Tạo role staging tách biệt

Tạo GitHub Environment `staging` có required reviewer và deployment branch riêng.
Không tạo lại OIDC provider account-wide. Dùng backend state và tfvars riêng:

```powershell
Copy-Item infrastructure/bootstrap/identity/staging.backend.hcl.example `
  infrastructure/bootstrap/identity/staging.backend.hcl
Copy-Item infrastructure/bootstrap/identity/staging.tfvars.example `
  infrastructure/bootstrap/identity/staging.tfvars

terraform -chdir=infrastructure/bootstrap/identity init -reconfigure `
  -backend-config=staging.backend.hcl
terraform -chdir=infrastructure/bootstrap/identity plan `
  -var-file=staging.tfvars -out=staging-identity.tfplan
```

State role staging nằm tại `livento/foundation/identity-staging.tfstate`; role chỉ
đọc/ghi `livento/staging/`. Không apply saved plan trước review trust subject,
permissions boundary, state prefix và policy ARN. Dùng identity quản trị tạm thời
từ IAM Identity Center để bootstrap, không dùng root hoặc access key dài hạn.

## 3. Khởi tạo production root

```powershell
Copy-Item infrastructure/environments/production/backend.hcl.example `
  infrastructure/environments/production/backend.hcl
Copy-Item infrastructure/environments/production/terraform.tfvars.example `
  infrastructure/environments/production/terraform.tfvars
terraform -chdir=infrastructure/environments/production init `
  -backend-config=backend.hcl
terraform -chdir=infrastructure/environments/production validate
```

Root production hiện đã ghép foundation, secure data node và 13 ECS process.
`enable_data_node=false` và `deploy_services=false` vẫn là mặc định fail closed.
Chỉ chạy plan/apply theo [runbook nền tảng AWS production](aws-production-platform.md)
sau khi chốt region, tải mục tiêu, retention, RTO/RPO và chính sách chi phí.

## 4. Phân quyền ECS đúng lớp

Module `infrastructure/modules/ecs-task-roles` tạo hai role:

- execution role: image pull, CloudWatch log và đọc đúng SSM/Secrets Manager ARN
  được task definition tham chiếu;
- task role: capability mà code ứng dụng trực tiếp gọi, mặc định không có policy.

Khi task definition có ADOT sidecar xuất trace sang X-Ray, đặt
`enable_xray_write=true`. Module chỉ thêm `xray:PutTraceSegments` và
`xray:PutTelemetryRecords`; không gắn policy X-Ray rộng và không cấp quyền đọc
secret cho task role.

Quyền `ssm:GetParameters`, `secretsmanager:GetSecretValue` và `kms:Decrypt` cho
secret injection phải nằm ở execution role. Không đưa chúng vào task role chỉ vì
container cần nhận biến môi trường.

## Cổng CI và vận hành

- CI pin Terraform `1.15.9`, chạy recursive fmt, init không backend và validate.
- CI chạy `terraform -chdir=infrastructure/bootstrap/identity test` bằng provider
  mô phỏng để chặn trust subject hoặc state prefix chéo môi trường và chặn
  deployment policy thiếu permissions boundary; test không gọi AWS thật.
- Workflow staging plan pin action theo commit SHA, chỉ cấp `id-token: write` cho
  job gắn protected Environment `staging`, kiểm tra expected account/role/boundary
  và không giữ saved plan. CD build image chỉ nhận quyền package/attestation tại
  đúng job publish; release-manifest không thể mint OIDC token.
- Production plan phải được lưu như artifact ngắn hạn, apply đúng reviewed plan.
- Không commit `.tfstate`, `.tfvars`, plan hoặc `.terraform/`.
- Bật CloudTrail cho thao tác S3/KMS/IAM; cảnh báo thay đổi bucket policy, KMS key,
  OIDC provider và Terraform role.
- Chỉ force-unlock bằng lock ID khi chắc chắn không còn writer hoạt động.
- State bucket có versioning; diễn tập restore object version trước production.

## Tài liệu chính thức

- [Terraform S3 backend và native lockfile](https://developer.hashicorp.com/terraform/language/backend/s3)
- [Terraform native tests](https://developer.hashicorp.com/terraform/language/tests)
- [AWS Terraform backend best practices](https://docs.aws.amazon.com/prescriptive-guidance/latest/terraform-aws-provider-best-practices/backend.html)
- [AWS IAM role cho GitHub OIDC](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_create-for-idp_oidc.html)
- [GitHub immutable OIDC subject claims](https://github.blog/changelog/2026-04-23-immutable-subject-claims-for-github-actions-oidc-tokens/)
- [GitHub OIDC với AWS](https://docs.github.com/en/actions/how-tos/secure-your-work/security-harden-deployments/oidc-in-aws)
- [Amazon ECS task execution IAM role](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/task_execution_IAM_role.html)
