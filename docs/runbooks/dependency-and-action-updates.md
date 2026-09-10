# Cập nhật dependency và GitHub Actions an toàn

Ngày cập nhật: 2026-08-27

## Mục tiêu

Dependabot mở PR định kỳ cho GitHub Actions, npm, các Go module và Docker image.
Không có tự động merge. Mọi thay đổi đi qua CI, review của CODEOWNERS và quy tắc
branch/ruleset trước khi vào `main`.

## Chính sách bắt buộc

- GitHub Action bên thứ ba phải dùng commit SHA đủ 40 ký tự và giữ chú thích
  phiên bản đã review, ví dụ `owner/action@<sha> # vX.Y.Z`.
- Mọi bước `actions/checkout` phải đặt `persist-credentials: false`.
- Chỉ job thực sự cần mới được cấp `id-token: write`, `packages: write` hoặc
  `attestations: write`; quyền mặc định workflow là `contents: read`.
- PR major version được review riêng. Minor/patch có thể được gom nhóm nhưng vẫn
  không được tự động merge.
- Không chấp nhận PR chỉ đổi tag phiên bản mà không cập nhật SHA tương ứng.

## Cấu hình GitHub ngoài repository

1. Bật Dependabot version updates và Dependabot security updates.
2. Tạo ruleset cho `main`: bắt buộc pull request, CI thành công, conversation đã
   resolve và ít nhất một CODEOWNER approve.
3. Không cho actor hoặc GitHub App bỏ qua ruleset, trừ tài khoản break-glass được
   giám sát và audit.
4. Bảo vệ Environment `staging` và `production` bằng reviewer, deployment branch
   restriction và cấm self-review. Nếu gói GitHub hiện tại không hỗ trợ protection
   cần thiết cho private repository, không bật workflow triển khai thay thế bằng
   trust rộng hơn.
5. Self-hosted runner, nếu có, phải ở bản tối thiểu mà các Actions Node 24 yêu cầu;
   runner tạm thời theo từng job được ưu tiên hơn runner tồn tại lâu.

## Quy trình review PR cập nhật

1. Đọc release notes và security advisory từ repository chính chủ.
2. Xác nhận tag release trỏ đúng commit SHA được đề xuất.
3. Kiểm tra quyền, input, runtime Node và thay đổi hành vi của Action.
4. Chạy toàn bộ CI, đặc biệt contract, build, audit, Trivy và Terraform validation.
5. Với base image, xác nhận digest theo từng kiến trúc và quét image bất biến.
6. Merge theo thứ tự nhỏ, quan sát lỗi production rồi mới cập nhật nhóm kế tiếp.

## Cổng kiểm tra cục bộ

```powershell
.\.cache\tools\actionlint\actionlint.exe .github\workflows\*.yml
go test -race -count=1 ./pkg/contract
.\scripts\production\Test-LiventoProductionReadiness.ps1 -SkipRemote
git -c core.safecrlf=false diff --check
```

Không chạy Terraform `apply` từ quy trình cập nhật dependency. Mọi thay đổi hạ
tầng phải qua plan riêng và xác nhận đúng account, role, state và Environment.

## Tài liệu chính thức

- [Dependabot options reference](https://docs.github.com/en/code-security/reference/supply-chain-security/dependabot-options-reference)
- [GitHub Actions security hardening](https://docs.github.com/en/actions/security-for-github-actions/security-guides/security-hardening-for-github-actions)
- [CODEOWNERS và required reviews](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/customizing-your-repository/about-code-owners)
