# Làm việc với Livento-API

Đọc [README](README.md), [kiến trúc và ranh giới](docs/architecture/repository-boundaries.md), [danh mục service](docs/architecture/service-catalog.md) và [chỉ mục tài liệu](docs/README.md) trước khi chọn nơi sửa.

## Chọn đúng nơi đặt mã

- `cmd/<service>/main.go`: khởi tạo dependency và vòng đời tiến trình. Nghiệp vụ đặt trong `internal` của service sở hữu dữ liệu; dùng các tầng đã có khi cần, không tạo đủ tầng rỗng cho service nhỏ.
- `pkg/<package>`: mã thực sự dùng chung; package tên ngắn, chữ thường, mô tả trách nhiệm. Không đưa logic riêng tenant/stream vào một thư mục `utils` tổng hợp; không import `internal` của service khác.
- File Go theo `snake_case.go`, test cạnh package bằng `_test.go`; tách file theo use case/trách nhiệm, giữ transaction và visibility. Tên service hiện hữu là contract với CI, image, Compose và hạ tầng; không đổi tên chỉ để đồng nhất hình thức.
- `migrations/NNNNNN_description.up.sql` và `.down.sql`: cặp migration có cùng version, không sửa lịch sử đã áp dụng; thay đổi mới có kế hoạch dữ liệu/rollback được review. Lệnh rollback có thể mất dữ liệu và không tự động chạy trong kiểm tra.
- `docs/openapi`: schema chuẩn của API và snapshot AI đã review. Contract test nằm cạnh package sử dụng. Snapshot embed có chủ đích, phải được kiểm tra hash; không xóa vì giống nội dung.
- `deployments`: cấu hình chạy/gateway/observability; `infrastructure`: Terraform; `scripts/production`: automation vận hành có chế độ kiểm tra. Hướng dẫn thao tác đặt tại `docs/runbooks/<kebab-case>.md`; quyết định dài hạn tại `docs/adr/NNNN-<kebab-case>.md`.

Không sửa project AI từ repository này. Thay đổi upstream cần cập nhật snapshot có review, quyền tenant/operator và facade; frontend tiêu thụ `/api/v1`, không được nhận credential nhà cung cấp.

## Kiểm tra trước khi review

Từ root repository, dùng Go theo `go.work`, Python 3 và PowerShell 7:

```powershell
python scripts/verify-repository-structure.py
./scripts/Test-Repository.ps1
# Khi toolchain C/race phù hợp (CI Linux đã cấu hình):
./scripts/Test-Repository.ps1 -Race
```

Gate kiểm tra format, structure, hợp đồng, test, vet và build toàn workspace. Binary kiểm chứng vào `build/verification/`; `make build-all` ghi vào `build/`. `make clean` chỉ dọn `build/`, không xóa Go cache dùng chung. Không commit artifact, log, `.env`, credential, state hoặc plan Terraform.

Với thay đổi API/migration/hạ tầng, bổ sung kiểm thử có ý nghĩa ở đúng package, kiểm tra tương thích của Web và chạy gate liên quan trong [CI/CD](docs/ci-cd.md). Ghi rõ test fixture, dry-run và kiểm tra dịch vụ thật; không gọi test đơn vị là nghiệm thu production.

## Review và phát hành

PR nêu vấn đề, hành vi sau sửa, kiểm chứng, thay đổi cấu hình/hợp đồng và rollback. Không áp dụng migration/deploy production trong thao tác kiểm tra cấu trúc. CODEOWNERS hiện có là fallback; người quản trị cần gán đội thực tế, quyền truy cập, ruleset yêu cầu review và required status checks trong GitHub. File cấu hình không tự bật các bảo vệ đó.

Báo cáo nhạy cảm theo [SECURITY](SECURITY.md). Các báo cáo migration là bằng chứng tại thời điểm tách; không sửa hash lịch sử để làm cho một thay đổi mới trông như đã có từ trước.
