# Livento AWS staging runbook

Mục tiêu của staging là kiểm thử một cấu hình tương đương production về bảo mật trước khi canary, không phải tạo thêm một stack Terraform bị sao chép và dễ drift. Staging và production dùng chung root `infrastructure/environments/production`; chúng khác backend state, biến môi trường, DNS, certificate, CIDR, tag và SSM hierarchy.

## Ranh giới bắt buộc

- Không chỉnh sửa dự án AI. `ai_runtime_base_url` chỉ trỏ tới endpoint staging đã được phê duyệt.
- Không dùng AWS root. GitHub chỉ assume role theo protected Environment đã duyệt;
  người bootstrap dùng IAM Identity Center/deployment role có MFA và quyền tối thiểu.
- OIDC subject phải chứa owner/repository ID bất biến; preview claim trong GitHub
  phải khớp trust policy trước khi tạo role staging.
- Không dùng `terraform workspace` để thay thế backend state. Staging phải dùng key `livento/staging/core.tfstate`; production dùng `livento/production/core.tfstate`.
- Không lưu token, external ID, origin verification token hoặc provider secret trong `.tfvars`, shell history hay artifact CI.
- Không `apply` cho tới khi kế hoạch, chi phí, DNS, ACM, backup/rollback và người phê duyệt đã được ghi nhận.
- `APP_ENV` vẫn là `production` trong staging để giữ TLS bắt buộc, cookie an toàn, webhook fail-closed, topic moderation và các guard bảo mật khác. `deployment_environment=staging` chỉ tách tài nguyên, telemetry và secrets.

## Chuẩn bị tệp cục bộ

Tạo các bản sao không được commit:

```powershell
$root = "infrastructure/environments/production"
Copy-Item "$root/staging.backend.hcl.example" "$root/staging.backend.hcl"
Copy-Item "$root/staging.tfvars.example" "$root/staging.tfvars"
```

Thay placeholder account, KMS key, ACM certificate, LiveKit và AI Runtime. Tệp staging phải giữ:

```hcl
deployment_environment = "staging"
public_api_url           = "https://api-staging.livento.me"
public_web_url           = "https://staging.livento.me"
```

Các tệp runtime trên bị `.gitignore` chặn. Không dùng `-var` cho secret. Secret chỉ đi qua biến môi trường được bảo vệ, ví dụ `TF_VAR_cloudflare_origin_verify_token` và `TF_VAR_livekit_egress_external_id`.

## Kiểm tra danh tính và state trước plan

Gate tĩnh chạy được trong CI, không gọi AWS và xác minh các example vẫn giữ đúng
ranh giới staging:

```powershell
./scripts/production/Test-LiventoStagingPrerequisites.ps1 -StaticOnly
terraform -chdir=infrastructure/bootstrap/identity test
```

Lệnh `terraform test` dùng AWS provider mô phỏng, không gọi account thật. Nó chặn
role có subject sai Environment, state prefix chéo môi trường và deployment policy
không có permissions boundary.

Sau khi đã tạo hai tệp local và thay toàn bộ placeholder, chạy gate runtime:

```powershell
./scripts/production/Test-LiventoStagingPrerequisites.ps1 `
  -ExpectedAccountId "123456789012" `
  -ExpectedDeploymentRoleName "livento-github-terraform-staging" `
  -ExpectedPermissionsBoundaryArn "arn:aws:iam::123456789012:policy/livento-terraform-permissions-boundary"
```

Gate runtime chỉ dùng API đọc và dừng nếu gặp một trong các điều kiện sau:

- caller là root, không phải đúng STS assumed role staging, sai account, thiếu/sai
  permissions boundary đã phê duyệt hoặc session dài hơn một giờ;
- backend có credential/profile, sai key `livento/staging/core.tfstate`, sai region,
  bucket không versioning/KMS/private hoặc KMS key chưa Enabled;
- tfvars còn placeholder, dùng production hostname, sai VPC/region hoặc bật service,
  data node hay recording role trong plan foundation đầu tiên;
- certificate ACM chưa `ISSUED`, không phủ cả API/web staging;
- DNS `api-staging.livento.me` hoặc `staging.livento.me` chưa có A/AAAA/CNAME.

Role chạy preflight cần quyền đọc tối thiểu: `sts:GetCallerIdentity`, `iam:GetRole`,
`acm:DescribeCertificate`, `s3:ListBucket`, `s3:GetBucketVersioning`,
`s3:GetBucketPublicAccessBlock`, `s3:GetEncryptionConfiguration` và
`kms:DescribeKey`. Script không request certificate, sửa DNS, tạo resource, plan
hay apply.

## GitHub protected plan-only workflow

Workflow `.github/workflows/terraform-staging-plan.yml` chỉ chạy thủ công trong
GitHub Environment `staging`; nhập chính xác `PLAN-STAGING`. Environment phải có
required reviewer, cấm self-review và chỉ cho branch/tag release đã duyệt. Nếu
gói GitHub của private repository chưa hỗ trợ required reviewer thì giữ workflow
bị vô hiệu hóa cho tới khi có protection tương đương; không hạ trust policy.

Khai báo các Environment variables sau, không dùng repository-wide secret hoặc
access key dài hạn:

| Biến | Ý nghĩa |
|---|---|
| `AWS_ACCOUNT_ID` | Account staging 12 chữ số được OIDC action kiểm tra. |
| `AWS_TERRAFORM_ROLE_ARN` | Exact role `livento-github-terraform-staging`. |
| `AWS_TERRAFORM_PERMISSIONS_BOUNDARY_ARN` | Boundary ARN đã phê duyệt và được preflight so khớp tuyệt đối. |
| `AWS_STATE_BUCKET` | Bucket state private/versioned/KMS. |
| `AWS_STATE_KMS_KEY_ARN` | KMS key state tại `ap-southeast-1`. |
| `AWS_ACM_CERTIFICATE_ARN` | Certificate `ISSUED` tại `ap-northeast-2`. |
| `LIVEKIT_URL` | Endpoint `wss://` staging. |
| `AI_RUNTIME_BASE_URL` | Endpoint `https://` staging; AI repository vẫn read-only. |
| `DATABASE_FINAL_SNAPSHOT_IDENTIFIER` | Tên final snapshot duy nhất, không placeholder. |

Workflow dùng OIDC credential tạm thời tối đa một giờ, `allowed-account-ids`,
preflight runtime rồi mới `init/validate/plan -detailed-exitcode`. Tệp backend,
tfvars, `.terraform` và saved plan chỉ tồn tại trong `RUNNER_TEMP`, không upload
artifact và bị xóa ở bước `always()`. Không có lệnh triển khai trong workflow.

## Validate và plan cách ly

Dùng data directory riêng để backend cache của staging không thể bị nhầm với production:

```powershell
$env:TF_DATA_DIR = "$PWD/.terraform-data/staging"
terraform -chdir=infrastructure/environments/production fmt -check
terraform -chdir=infrastructure/environments/production init -reconfigure -input=false -backend-config=staging.backend.hcl
terraform -chdir=infrastructure/environments/production validate
terraform -chdir=infrastructure/environments/production plan -input=false -lock-timeout=5m -var-file=staging.tfvars -out=staging.tfplan
terraform -chdir=infrastructure/environments/production show -no-color staging.tfplan
Remove-Item Env:TF_DATA_DIR
```

Plan đầu tiên vẫn tạo foundation có chi phí như VPC, ALB, RDS, ECS capacity, S3, KMS, logging và alarms dù `deploy_services=false`. Chưa được apply chỉ vì plan thành công.

Không chạy `init` với backend thật hoặc tạo saved plan cho tới khi runtime preflight
đạt. Backend configuration được ghi vào `.terraform` và saved plan; tuyệt đối không
đưa access key, secret key hoặc session token vào `-backend-config`.

## Tiêu chí duyệt plan

- Mọi tên/tag tài nguyên chứa `staging`; production hiện hữu không bị update, replace hoặc destroy.
- SSM chỉ nằm dưới `/livento/staging`; không có `/livento/prod` trong staging plan.
- VPC dùng `10.52.0.0/16`; database không public; ALB chỉ nhận Cloudflare CIDR; TLS/IMDSv2/KMS/logging/alarm vẫn bật.
- Staging target groups chứa tên môi trường; không đụng tên target group production.
- Final snapshot identifier là duy nhất và không còn placeholder.
- Budget/alert email đúng, forecast chi phí được chấp thuận, và rollback owner đã được chỉ định.
- `deploy_services`, `enable_data_node` và `enable_livekit_recording_role` chỉ bật ở các plan riêng sau khi secrets/provider prerequisites hoàn tất.

## Trình tự rollout sau phê duyệt

1. Apply foundation bằng release role, lưu plan artifact đã duyệt và kiểm tra alarms/backup.
2. Khởi tạo SSM staging bằng scripts production với prefix `/livento/staging`; tuyệt đối không dùng prefix mặc định `/livento/prod`.
3. Chạy migrations theo database staging và ghi migration 34; không trỏ nhầm production.
4. Bật data node hoặc external data plane đã được xác nhận; chạy TLS smoke với prefix staging.
5. Bật services bằng 13 image digest bất biến, Cloudflare origin token và LiveKit AssumeRole đã xác minh.
6. Chạy health, Studio E2E, comment-relay canary rồi staging baseline. Không dùng token/project production.
7. Chỉ promote đúng digest đã vượt qua staging; rollback bằng manifest/plan trước đó nếu SLO hoặc security gate thất bại.

## Rollback

Không dùng `terraform destroy` như rollback thông thường. Với service regression, khôi phục image digest/manifest trước. Với thay đổi foundation, áp dụng plan đảo ngược đã review; giữ RDS final snapshot, S3 versioning và log/audit. Nếu staging cần ngừng để tiết kiệm chi phí, lập kế hoạch decommission riêng có inventory, export bằng chứng và phê duyệt xóa dữ liệu.

## Tài liệu chính thức

- [AWS root user best practices](https://docs.aws.amazon.com/IAM/latest/UserGuide/root-user-best-practices.html)
- [AWS IAM role cho GitHub OIDC](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_create-for-idp_oidc.html)
- [GitHub immutable OIDC subject claims](https://github.blog/changelog/2026-04-23-immutable-subject-claims-for-github-actions-oidc-tokens/)
- [GitHub deployment environments and required reviewers](https://docs.github.com/en/actions/reference/workflows-and-actions/deployments-and-environments)
- [AWS official configure-aws-credentials action](https://github.com/aws-actions/configure-aws-credentials)
- [Terraform S3 backend và native lockfile](https://developer.hashicorp.com/terraform/language/backend/s3)
- [Terraform backend credential safety](https://developer.hashicorp.com/terraform/language/backend)
- [Terraform native tests](https://developer.hashicorp.com/terraform/language/tests)
- [Terraform mock providers](https://developer.hashicorp.com/terraform/language/tests/mocking)
- [ACM DNS validation](https://docs.aws.amazon.com/acm/latest/userguide/dns-validation.html)
