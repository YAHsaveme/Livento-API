# Quản trị người dùng và quyền workspace

## Phạm vi

`tenant-service` là nguồn dữ liệu chuẩn cho tư cách thành viên và vai trò. `auth-service` đưa `tenant_ids` và `tenant_roles` vào access token ngắn hạn; các service nghiệp vụ dùng `WorkspaceContext` để đối chiếu `{tenantID}` trên route với claim tương ứng.

| Thao tác | Owner | Admin | Member |
| --- | --- | --- | --- |
| Xem workspace và thành viên | Có | Có | Có |
| Mời qua email | Có | Có | Không |
| Thu hồi lời mời | Có | Có | Không |
| Đổi vai trò admin/member | Có | Không | Không |
| Xóa member | Có | Có | Không |
| Xóa admin | Có | Không | Không |
| Chuyển quyền sở hữu | Có | Không | Không |
| Xóa workspace | Có | Không | Không |

Mỗi workspace chỉ có một owner. Vai trò owner không được gán qua API đổi vai trò hoặc API lời mời; chỉ endpoint chuyển quyền sở hữu được phép thay đổi owner.

## Vòng đời lời mời

1. Owner hoặc admin gửi email và vai trò `admin` hoặc `member`.
2. Backend tạo token ngẫu nhiên 256 bit, chỉ lưu SHA-256 của token trong PostgreSQL.
3. Token thô chỉ xuất hiện trong URL gửi qua SMTP và không được trả về API hoặc ghi log.
4. Người nhận đăng nhập hoặc đăng ký bằng đúng email được mời, sau đó chấp nhận tại `/tham-gia?token=...`.
5. Repository khóa hàng lời mời, tạo membership và đánh dấu `accepted` trong cùng transaction.
6. Lời mời hết hạn được chuyển thành `expired` khi gửi lại cùng email; danh sách không trả lời mời đã hết hạn.

TTL mặc định là `72h`, cấu hình bằng `WORKSPACE_INVITATION_TTL`.

## Cấu hình bắt buộc

```dotenv
PUBLIC_WEB_URL=https://ten-mien-frontend-cua-ban.vn
WORKSPACE_INVITATION_TTL=72h
SMTP_HOST=smtp.example.com
SMTP_PORT=587
SMTP_USER=
SMTP_PASS=
SMTP_SENDER=noreply@example.com
# Optional mailbox for replies to invitation and account email.
SMTP_REPLY_TO=support@example.com
```

`PUBLIC_WEB_URL` production phải dùng HTTPS. Nếu SMTP hoặc URL công khai chưa hợp lệ, API gửi lời mời trả `503` và lời mời vừa ghi sẽ được thu hồi.

## Cập nhật claim

Sau khi tạo workspace, chấp nhận lời mời hoặc chuyển owner, frontend gọi `/auth/refresh` để nhận access token mới. Access token hiện tại có TTL 15 phút; khi thu hồi thành viên, các endpoint nhạy cảm của tenant-service vẫn truy vấn membership trực tiếp, còn các service dùng claim sẽ hết quyền muộn nhất khi token cũ hết hạn.

## Kiểm tra vận hành

1. Chạy migration `000019_workspace_invitations_rbac.up.sql`.
2. Đăng nhập owner và gửi lời mời đến hộp thư kiểm thử thật.
3. Xác nhận API không trả `token_hash` hoặc token thô.
4. Thử chấp nhận bằng email khác và xác nhận nhận `400`.
5. Chấp nhận bằng email đúng, refresh phiên và mở một route workspace.
6. Thử đổi `{tenantID}` sang workspace không thuộc token và xác nhận nhận `403`.
7. Chuyển owner, kiểm tra owner cũ thành admin và toàn workspace chỉ còn đúng một owner.
