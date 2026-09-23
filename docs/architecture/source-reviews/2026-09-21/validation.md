# Biên bản kiểm chứng ngày 21/09/2026

Phạm vi thay đổi: hồ sơ nguồn/kế hoạch/backlog trong API và Web; công cụ Python kiểm chứng local; thư viện skill tĩnh được người dùng yêu cầu; lịch heartbeat hiện hữu. Không thay code runtime sản phẩm, migration, quyền hoặc triển khai môi trường.

## Bằng chứng đã đạt

| Kiểm tra | Kết quả / phạm vi |
|---|---|
| `python scripts/test-source-review-tools.py` | 12 test offline PASS: file drift/missing, missing hash, path escape, incomplete tree/inventory, network failure, diff add/remove, allowlist, reuse cùng commit, prior failed check và capacity invalid/overflow inputs/backlog drain |
| `python scripts/review-skill-sources.py --local-only` | 542 file hash trong 4 manifest khớp. MiroFish wrapper được hash riêng, chưa sửa |
| Source audit với `--repository-report` và `--prior-review` | 37 nguồn GitHub xác minh, npm autoskills 0.3.6; lần cuối 14:53 UTC: 27 unchanged, 10 changed, không unverified. Xem [JSON](final-source-audit.json) |
| `python scripts/verify-ai-contracts.py --ai-root ../ai-livestream-commerce-vn` | 4 schema/60 operation, local refs và embedded catalog khớp upstream checkout |
| `python scripts/sync-runtime-operations-contract.py --check` | Operator OpenAPI bundle khớp |
| `go test ./internal/facebookapi ./internal/provideroauth -count=1` trong platform connector | Toàn bộ hai package PASS |
| Test filter `Facebook|IntegrationCatalog|IntegrationReadiness|PlatformOAuth` trong usecase/http | PASS; không suy ra mọi test trong service đã chạy bởi filter này |
| `go test ./platformwebhooks -run Facebook -count=1` trong pkg | PASS |
| `npm run test:api --prefix apps/studio` | 22/22 PASS; không phải browser hoặc Meta canary |
| API `verify-repository-structure.py`; Web `npm run check:structure` | PASS ranh giới/thư mục/module/ownership |
| Web Prettier trên 4 tài liệu thay đổi | PASS sau bổ sung cuối ngày |
| Local links/JSON | 7 tài liệu mới liên kết đúng file local; 7 JSON evidence parse được. 13 ID FB-00–FB-12 và 12 ID NT-00–NT-11 có đầy đủ ở API/Web |
| `scripts/Test-Repository.ps1` với cache local riêng | **PASS 14 module**: structure, format, AI contracts, tests, vet và build. Không bật race detector; không suy ra provider canary |
| Automation đã lưu | Heartbeat ACTIVE, thứ Hai 09:00 theo timezone task Asia/Saigon; target đúng task hiện tại; prompt giữ im lặng khi không có thay đổi đáng xử lý, nguồn skill chỉ đọc, có baseline kỳ trước |

## Gate toàn workspace và môi trường local

`scripts/Test-Repository.ps1` được chạy theo CONTRIBUTING. Cache Go dùng chung có ZIP/module hỏng (x/crypto; kiểm tra cache còn phát hiện grpc-gateway/testify/OTel metric/yaml). Không tắt checksum hoặc sửa go.sum để bỏ qua lỗi. ZIP x/crypto v0.55.0 được tải lại từ proxy chính thức và xác minh `h1:+KWHjbgOaAQ66dh/YlkZKHlz9ZUlq61AFirAR9ntP8M=`; thư mục giải nén cũ vẫn hỏng. Thao tác move bị cản bởi file read-only, và automatic approval review chặn lệnh xóa thư mục cache với thông báo `blocked by policy`; không tiếp tục xóa cache dùng chung.

Đã chuyển sang GOMODCACHE riêng trong `.tmp/source-review/go-mod-cache`, chỉ áp dụng cho shell kiểm chứng, không sửa cấu hình Go/Codex toàn cục. Lần đầu với cache riêng vượt qua ai-host, sau đó bị timeout mạng khi tải dependency cho ai-publisher-agent. Lần chạy lại với cùng cache hoàn tất **PASS: 14 modules; structure, format, AI contracts, tests, vet and build**. Log `.tmp/source-review/full-gate-isolated-retry.log` bị ignore, không nhập Git. Cache dùng chung chưa được tuyên bố sửa xong; lần chạy mặc định khác có thể vẫn gặp lỗi cache. Không sửa go.mod/go.sum/go.work hoặc tắt sum.golang.org.

Lệnh tái hiện trong PowerShell từ API root, chỉ ảnh hưởng shell hiện tại:

```powershell
$env:GOMODCACHE = Join-Path (Get-Location).Path '.tmp/source-review/go-mod-cache'
./scripts/Test-Repository.ps1
```

## Gate sản phẩm còn mở

- Version Meta của môi trường triển khai, granted scopes/tasks, Business Verification/App Review và eligibility thực của Page.
- Provider quota/region, subscription và canary start/comments/AI/media/end thực; không gọi Meta mutations trong rà soát.
- Notification implementation NT-00–NT-11, integration DB/Kafka, tenant RLS bằng role thực, deletion/restore, browser PC/tablet/mobile, fault injection và benchmark.
- 500.000 delivery/phút, 12.500 attempt/s và 36 TB là giả định tính toán; JSON được gắn `is_benchmark=false`, không được đưa vào số liệu khách hàng.

Hai repository bị cấm sửa được kiểm tra riêng bằng git status: AI sạch tại `eead8f2e211b77c4c40e925c7c8e6d7284634684`, product-spec sạch tại `366f28a19745129d6d22fa2eefccdc86c6a8532c`. Chưa commit/push/deploy/publish và không gửi code, hội thoại hoặc dữ liệu khách hàng đến dịch vụ mới. Các repo runtime trong danh sách skill chưa được cài/chạy.
