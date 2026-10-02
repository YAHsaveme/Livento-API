# AI Request Claim Integrity

## Phạm vi

`cmd/ai-connector-service/internal/repository/postgres_ai_request_repo.go` giữ identity ổn định
của một lần giao việc AI (chat input) trong bảng `ai_requests`. Bốn đường ghi chính:

- `ClaimAIRequest` — tạo hoặc nhận lại claim, trả `Acquired` khi đúng một worker sở hữu việc.
- `CompleteAIRequest` / `FailAIRequest` — ghi kết quả, chặn bằng fence trạng thái terminal.
- `ReleaseAIRequestClaim` — bỏ lock cho một kết quả **retryable**, không tiêu thụ identity.

## Bốn tính chất phải giữ được

1. **Redelivery đồng thời không tạo thêm một hành động đang chạy.** Hai lần `ClaimAIRequest`
   cùng idempotency key: đúng một lần `Acquired`, một lần `Duplicate`, và bảng có đúng một dòng.
2. **Release retryable giữ identity dùng được lại.** Claim → release → claim phải thành công, và
   attempt tăng đúng một lần.
3. **Worker cũ không ghi đè claim hoặc kết quả mới hơn.** Completion từ worker không còn sở hữu
   claim trả `ErrAIRequestStaleClaim` và kết quả mới hơn phải còn nguyên.
4. **Claim là giao dịch nguyên tử.** Insert bị từ chối không để lại dòng nửa vời; reclaim lỗi sau khi
   đã stage `attempt_count + 1` phải rollback trọn vẹn, giữ nguyên `request_id` và `locked_until` cũ.

## Trạng thái terminal phải khớp ở ba nơi

`non_deliverable` (bounded retry exhaustion) được khai trong `domain/idempotency.go` và được `FailAIRequest`
ghi ra. Ba danh sách phải cùng một danh sách:

- claim path — coi là terminal thì redelivery chỉ nhận `Duplicate`, không lấy lại claim.
- write fence `AND status NOT IN (...)` trên complete và fail.
- CHECK constraint `ai_requests_status_check` trong migration.

Các danh sách này đã trôi lệch một lần: `000044_ai_request_non_deliverable_status` thêm
`non_deliverable` vào CHECK (trước đó `FailAIRequest` với status này bị Postgres từ chối), và
claim path vẫn tái nhận identity đã cạn retry. `TestAIRequestTerminalStatusesAgreeAcrossRepositoryAndMigration`
giữ ba danh sách không trôi lệch nữa.

## Kiểm thử cục bộ

Suite đọc `LIVENTO_AI_REQUEST_TEST_DATABASE_URL` và chỉ chấp nhận database tên
`livento_ai_request_test` trên `localhost` hoặc `127.0.0.1`. Dùng một PostgreSQL disposable, không
trỏ vào database khách hàng. Mỗi test tạo và dọn schema riêng, áp dụng migration thật 000001/000011/000044.

```bash
# PostgreSQL 16 disposable, cổng ephemeral do Docker chọn:
docker run -d --name livento-ai-request-pg -e POSTGRES_USER=<user> -e POSTGRES_PASSWORD=<pass> \
  -e POSTGRES_DB=livento_ai_request_test -p 127.0.0.1::5432 postgres:16

# Giá trị biến dưới đây lấy từ secret của môi trường kiểm thử, không ghi cứng trong tài liệu.
export LIVENTO_AI_REQUEST_TEST_DATABASE_URL="<scheme>://<user>:<pass>@127.0.0.1:<port>/livento_ai_request_test?sslmode=disable"

cd cmd/ai-connector-service
# Chay CA package (khong dung -run): moi test co Postgres deu chay khi co bien env.
go test -race -count=1 -v ./internal/repository/ ./internal/usecase/
```

Hai package dung Postgres: `internal/repository` (`TestPostgresAI*`, `TestReviewStaleWorker*`)
va `internal/usecase` (`TestRealHTTP*`, nhanh `postgres` cua tung test). Khong loc bang `-run`
vi se bo sot test moi. Hai package tranh nhau `CREATE EXTENSION` tren cung database; helper da
retry dung loi 23505 `pg_extension_name_index`, nhung neu thay loi do thi chay lai voi `-p 1`.

Khi không có biến test database, suite báo `SKIP` chứ không pass. Ghi rõ skip so với pass trong báo cáo.
Không có Postgres thì các test này **không** chạy — suy ra hành vi từ unit test trên fake là không đủ,
vì fence, transaction rollback và tranh chấp claim đều là hành vi của Postgres.

## CI hiện chưa chạy suite này

`.github/workflows/ci.yml` **không** khai báo `services:` Postgres và **không** set
`LIVENTO_AI_REQUEST_TEST_DATABASE_URL`. CI chạy `go test -race ./...` không có database, nên toàn bộ
suite `TestPostgresAI*` và `TestReviewStaleWorker*` báo `SKIP` ở **mọi** lần chạy.

Nghĩa là CI xanh **không** nói gì về claim fence, transaction rollback hay tranh chấp claim. Xanh
lúc đó chỉ phản ánh unit test trên fake store. Đừng đọc một CI xanh là bằng chứng fence đúng.

Việc nối Postgres vào CI là PR riêng, không nằm trong P0-FB-013. Tới lúc đó xoá mục này.
