# TikTok Shop: định danh người bán và vòng đời token

Mốc đối chiếu: 14/09/2026. Phạm vi là seller authorization của TikTok Shop, tách khỏi TikTok Login Kit và quyền LIVE.

## Hợp đồng đã đối chiếu

[Authorization guide](https://partner.tiktokshop.com/docv2/page/authorization-guide-202309) mô tả `user_type=0` cho seller, `1` cho creator và `3` cho partner. Cả cấp token và làm mới token trả `open_id`; `access_token_expire_in` và `refresh_token_expire_in` là Unix timestamp, không phải TTL tính theo giây từ hiện tại. Luồng seller chỉ chấp nhận loại 0. Một seller có thể có nhiều shop; `open_id` không được thay bằng shop ID.

[Get Shop Webhooks](https://partner.tiktokshop.com/docv2/page/get-shop-webhooks-202309) yêu cầu seller access token, `shop_cipher`, scope `seller.authorization.info` và chữ ký request; GET `/event/202309/webhooks` trả danh sách `event_type`, `address`, `create_time`, `update_time`. [Update Shop Webhook](https://partner.tiktokshop.com/docv2/page/update-shop-webhook-202309) dùng PUT với address/event_type. Hai hợp đồng này đã đọc trên portal chính thức nhưng chưa được nối thành tính năng đồng bộ Shop trong Livento.

## Kiểm soát trong Livento

- Trước truy vấn authorized shops, phản hồi đổi mã phải có `code=0`, `user_type=0`, seller `open_id`, access/refresh token và hai mốc hết hạn còn hiệu lực. Thiếu code không bị hiểu thành thành công mặc định.
- Mỗi kết nối shop giữ shop ID/cipher/region và seller_open_id/seller_user_type trong metadata. Trường hợp seller chưa có shop cũng giữ seller_open_id; không tự tạo shop giả từ seller.
- Đọc token từ PostgreSQL mang seller_open_id tới provider refresh trong cùng cơ chế khóa/kiểm tra revision hiện có. Refresh chỉ chấp nhận cùng seller và loại seller; phản hồi sai không ghi token hoặc scope mới vào database.
- `granted_scopes`/`granted_permissions` trả mảng rỗng nghĩa là xóa quyền cũ. Nếu các trường bị lược bỏ trong hợp đồng cũ, giữ tập quyền đã lưu; không tự bổ sung configured scopes. Mỗi API nghiệp vụ mới vẫn phải kiểm tra quyền đã cấp của chính connection.
- Client OAuth Shop từ chối HTTP redirect để không chuyển query chứa credential hoặc header seller token sang endpoint khác.
- Kết nối cũ thiếu seller_open_id cần cấp quyền lại trước refresh. Lỗi định danh được ánh xạ sang `PLATFORM_AUTHORIZATION_REQUIRED` (409). Callback Studio hướng dẫn dùng tài khoản người bán và quay lại Studio bắt đầu yêu cầu mới, không phát lại authorization code.
- Lần cấp quyền mới lưu authorization_granted_at_unix; refresh không tự thay thời điểm cấp quyền này.

Không thêm migration cho phần này: dùng metadata hiện có của platform_connections và credential encryption hiện hữu. Phát hành backend trước frontend. Không ghi token, app secret, auth code vào hướng dẫn hoặc log.

## Kiểm chứng và phần còn mở

### Event API client — 14/09/2026

`pkg/tiktokshop` đã có `GetShopWebhooks`, `UpdateShopWebhook`, `DeleteShopWebhook` cho `/event/202309/webhooks`, dùng seller token trong header và shop_cipher trong query được ký. Chữ ký dùng chung với authorized-shops của OAuth, ký đúng JSON bytes. [Hướng dẫn ký chính thức](https://partner.tiktokshop.com/docv2/page/sign-your-api-request) và [Delete Shop Webhook](https://partner.tiktokshop.com/docv2/page/delete-shop-webhook-202309) đã đọc trực tiếp trên portal. DELETE dùng body event_type, thành công cả khi topic đã vắng.

Client không tự retry thao tác thay đổi subscription. Sau lỗi mạng không rõ kết quả, lớp điều phối phải GET đối soát trước khi quyết định gửi lại. Chặn redirect, giới hạn response 1 MiB, yêu cầu code=0 và object data, không trả raw provider message/body hoặc lỗi transport chứa credential. GET kiểm tra số lượng và topic trùng để không coi danh sách không đầy đủ là cấu hình hợp lệ. Callback mới phải dùng HTTPS không có userinfo/fragment; đây là giới hạn Livento.

Đây chưa phải API workspace hoặc tính năng Studio: service phải kiểm tra tenant, seller identity, granted scope và lấy token/cipher cùng connection trước khi gọi client. Chưa tự đăng ký hoặc xóa webhook thật. Cần grant chung, receiver/projector và UI trạng thái đồng bộ trước khi bật automation Shop. Không thay schema database cho riêng client này.

Kiểm chứng riêng Event API: 6 test cấp hàm, gồm 15 tình huống phản hồi, chạy HTTPS fixture và đối chiếu vector ký chính thức. `scripts/Test-Repository.ps1` chạy lại thành công cho 14 module, format/structure/contracts/test/vet/build. Lượt client này không bật PostgreSQL integration environment, không chạy lại browser Studio vì chưa thay code UI, và chưa gọi Event API với merchant thật. Kết quả PostgreSQL/Studio ở đoạn dưới thuộc mốc seller authorization trước đó.

Provider tests bao phủ creator/partner/type thiếu, seller thiếu, code thiếu/null, timestamp sai, refresh token thiếu, seller đổi khi refresh, mảng quyền rỗng và redirect. PostgreSQL integration test chạy đường repository → OAuth service → HTTPS provider fixture → encrypted token update, kiểm tra seller vẫn đúng, quyền cũ được xóa và phản hồi khác seller không đổi bản ghi.

Cần hoàn thiện mô hình grant dùng chung khi một seller có nhiều shop: hiện credential và khóa refresh vẫn theo connection. Không coi khóa theo connection là bằng chứng đã xử lý rotation giữa các shop của cùng seller. Tiếp theo là receiver và projection của seller deauthorization/upcoming expiration, sau đó mới tự động reconcile Event API và mở rộng sản phẩm/đơn hàng. Hiện chưa có bằng chứng callback Shop nhận và xử lý trọn vẹn trong Livento, chưa có canary với app/merchant thật, chưa chứng minh đầy đủ quyền hoặc thị trường được duyệt. Không dùng cờ cấu hình catalog làm bằng chứng các nghiệp vụ này đã hoạt động.


Kiểm chứng chốt 14/09/2026: `scripts/Test-Repository.ps1` đạt 14 module với PostgreSQL 16 tạm thời bật cho integration tests. Studio 45 unit/API tests và typecheck/build/PWA generation đạt. Fixture callback shop-seller-required hiển thị đúng hướng dẫn, số lần đổi mã = 1, query được xóa, không tràn ngang ở 360 px và không có lỗi console. Chưa có gọi API bằng merchant thật. Không thay đổi repository AI.
