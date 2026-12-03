# Kết nối các kênh bán hàng và livestream với LIVENTO

Tài liệu này dành cho chủ tài khoản doanh nghiệp. Không nhập khóa bí mật, access token hoặc stream key vào tài liệu, GitHub, Vercel frontend hay biến `VITE_*`. Toàn bộ bí mật phải nằm trong secret manager của backend.

## 1. Những gì LIVENTO đã hỗ trợ

| Kênh | Kết nối tài khoản | Phát livestream | Bình luận/cập nhật | Bán hàng |
|---|---|---|---|---|
| TikTok | Login Kit chính thức | RTMP/quyền LIVE do TikTok cấp | Webhook đã xác thực | Đăng nội dung; TikTok Shop dùng kết nối riêng |
| TikTok Shop | Seller authorization, nhiều shop | Không thay thế TikTok LIVE | Webhook sau khi cấu hình | Nền tảng an toàn để đồng bộ sản phẩm và đơn hàng sau khi được cấp scope |
| YouTube | Google OAuth cho kênh | Kho RTMPS mã hóa | WebSub và live chat theo quyền | Không áp dụng |
| Facebook | Meta OAuth, tự nhận các Page đủ quyền | Live Video/RTMPS sau App Review | Graph Webhooks có chữ ký | Theo quyền app được duyệt |
| Twitch | Twitch OAuth | Kho RTMPS mã hóa | Helix/EventSub và chat theo scope | Không áp dụng |
| Instagram | Meta/Instagram và kho RTMP | Live Producer/RTMP khi đủ điều kiện | Graph Webhooks theo quyền | Nội dung theo quyền được duyệt |
| Shopee Live, LazLive | Seller/partner account | RTMP/API khi đối tác cấp | Push/webhook theo chương trình | Sản phẩm, đơn hàng theo quyền seller |
| Zalo OA | Zalo OA/OpenAPI | Không có API tạo live công khai tương đương | Tin nhắn, nội dung và webhook OA | Dẫn khách tới live/shop bên ngoài |
| LinkedIn Live, X, Kick | OAuth/API theo chương trình | RTMP/API khi đủ điều kiện | Webhook/sự kiện khi được cấp | Tùy nền tảng |
| Nền tảng khác | Không cần OAuth | Kho RTMP tùy chỉnh | Webhook HMAC chuẩn LIVENTO | Payload commerce chuẩn hóa |

Trong production, LIVENTO từ chối kết nối nếu thiếu mã hóa token, callback không nằm trong allowlist, app chưa được duyệt hoặc host RTMP chưa được cho phép.

## 2. Địa chỉ dùng chung

Frontend hiện tại:

- `https://livento.vercel.app`
- Callback TikTok Login Kit: `https://livento.vercel.app/tiktok/oauth/callback`
- Callback YouTube, Facebook, Twitch và TikTok Shop: `https://livento.vercel.app/platforms/oauth/callback`

Backend phải có một domain HTTPS ổn định, ví dụ `https://api.livento.vn`. Thay `<API_DOMAIN>` bên dưới bằng domain thật:

- TikTok webhook: `https://<API_DOMAIN>/api/v1/webhook/tiktok`
- Facebook webhook: `https://<API_DOMAIN>/api/v1/webhook/facebook`
- YouTube WebSub callback: `https://<API_DOMAIN>/api/v1/webhook/youtube`
- Twitch EventSub callback: `https://<API_DOMAIN>/api/v1/webhook/twitch`
- TikTok Shop webhook: chỉ khai báo sau khi bộ xác minh chữ ký production đã kiểm thử thành công.

Backend cần:

```dotenv
PUBLIC_WEB_URL=https://livento.vercel.app
PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS=https://livento.vercel.app
PLATFORM_OAUTH_STATE_SECRET=<RANDOM_SECRET_AT_LEAST_32_BYTES>
PLATFORM_TOKEN_ENCRYPTION_KEY_ID=v1
PLATFORM_TOKEN_ENCRYPTION_KEY=<BASE64_32_RANDOM_BYTES>
BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES=<OFFICIAL_PROVIDER_HOSTS_ONLY>
```

Không tự đoán host RTMP. Chỉ thêm hostname hiển thị trong trang quản trị của chính tài khoản hoặc tài liệu chính thức của nền tảng.

### Cấu hình nhanh: chỉ lấy key và dán

Với máy chủ free-preview, chạy `./configure-secrets.sh` trong `/opt/livento`. Script tự sinh toàn bộ khóa do LIVENTO quản lý, ẩn nội dung khi nhập credential và chỉ ghi vào `/opt/livento/runtime.env` với quyền `0600`. Không sửa `.env.example` để chứa key thật.

| Nền tảng | Nơi lấy credential | Biến cần dán vào backend |
|---|---|---|
| TikTok | [LIVENTO trên TikTok for Developers](https://developers.tiktok.com/app/7649959505186834448/pending) → App details → Credentials | `TIKTOK_CLIENT_KEY`, `TIKTOK_CLIENT_SECRET` |
| TikTok Shop | [TikTok Shop Partner Center](https://partner.tiktokshop.com/) → App & Service | `TIKTOK_SHOP_APP_KEY`, `TIKTOK_SHOP_APP_SECRET`, `TIKTOK_SHOP_SERVICE_ID` |
| YouTube | [Google Cloud Credentials](https://console.cloud.google.com/apis/credentials) → OAuth 2.0 Client IDs | `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` |
| Facebook | [Meta Apps](https://developers.facebook.com/apps/) → App settings → Basic | `FACEBOOK_APP_ID`, `FACEBOOK_APP_SECRET`, `FACEBOOK_GRAPH_API_VERSION` |
| Twitch | [Twitch Developer Console](https://dev.twitch.tv/console/apps) → Manage | `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET` |
| Shopee | [Shopee Open Platform](https://open.shopee.com/) → Console → App | `SHOPEE_PARTNER_ID`, `SHOPEE_PARTNER_KEY` |
| Lazada | [Lazada Open Platform](https://open.lazada.com/) → App Console | `LAZADA_APP_KEY`, `LAZADA_APP_SECRET` |
| Zalo OA | [Zalo for Developers](https://developers.zalo.me/) → Ứng dụng của tôi | `ZALO_APP_ID`, `ZALO_APP_SECRET` |
| X | [X Developer Portal](https://developer.x.com/en/portal/dashboard) → Project/App → Keys | `X_CLIENT_ID`, `X_CLIENT_SECRET` |
| LinkedIn | [LinkedIn Developers](https://www.linkedin.com/developers/apps) → Auth | `LINKEDIN_CLIENT_ID`, `LINKEDIN_CLIENT_SECRET` |
| Kick | [Kick Developer](https://dev.kick.com/) → Apps | `KICK_CLIENT_ID`, `KICK_CLIENT_SECRET` |

Sau khi dán key trên máy chủ free-preview, chạy:

```bash
cd /opt/livento
./set-external-credential.sh TIKTOK_CLIENT_KEY
./set-external-credential.sh TIKTOK_CLIENT_SECRET
./check-platform-config.sh
```

`set-external-credential.sh` cập nhật đúng một biến bằng nhập ẩn, kể cả `BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES`, và không xoay JWT hoặc khóa mã hóa đang dùng. Chạy `./set-external-credential.sh --list` để xem toàn bộ tên được hỗ trợ. Lệnh kiểm tra chỉ hiển thị tên biến còn thiếu, không hiển thị giá trị. Thêm `--require-partners` khi muốn bắt buộc cả Shopee, Lazada, Zalo, X, LinkedIn và Kick. Trên Windows có thể dùng `scripts/production/Test-LiventoPlatformConfig.ps1`. Nếu dùng AWS SSM thay vì free-preview, chạy `Initialize-LiventoSecrets.ps1 -KmsKeyId <platform-kms-key-arn> -Apply` một lần để sinh khóa nội bộ, rồi dùng `Set-LiventoExternalSecret.ps1 -Name <TÊN_BIẾN> -KmsKeyId <platform-kms-key-arn>` cho từng credential do nền tảng cấp.

## 3. TikTok Login Kit, Content Posting và TikTok LIVE

Mở app LIVENTO tại [TikTok for Developers](https://developers.tiktok.com/app/7649959505186834448/pending) hoặc vào [Developer Portal](https://developers.tiktok.com/apps/).

1. Vào **Products** và thêm **Login Kit**.
2. Trong Web/Desktop, thêm redirect URI chính xác: `https://livento.vercel.app/tiktok/oauth/callback`.
3. Trong **Scopes**, bắt đầu với `user.info.basic`. Chỉ thêm `video.upload` hoặc `video.publish` khi giao diện tương ứng và video review đã sẵn sàng.
4. Trong **Webhooks**, điền callback TikTok trên backend HTTPS.
5. Tạo lại Client Secret nếu secret từng xuất hiện trong ảnh, log hoặc chat. Cập nhật secret mới vào backend secret manager; không dùng lại secret cũ.
6. Điền backend secrets `TIKTOK_CLIENT_KEY`, `TIKTOK_CLIENT_SECRET`, `TIKTOK_REDIRECT_URI`, `TIKTOK_OAUTH_STATE_SECRET`.
7. Giữ `TIKTOK_LIVE_RTMP_ENABLED=false` và `TIKTOK_LIVE_PARTNER_APPROVED=false` cho tới khi TikTok hoặc tài khoản creator cấp luồng LIVE/RTMP hợp lệ.
8. Quay video review: đăng nhập LIVENTO, mở Studio, kết nối TikTok, đồng ý quyền, trở lại Studio, hiển thị tài khoản đã kết nối và chức năng sử dụng đúng scope.

TikTok Login Kit là OAuth cho tài khoản và Content Posting là đăng video; chúng không tự tạo phòng TikTok LIVE hoặc trả stream key. Stream key LIVE chỉ được đưa vào kho đích phát mã hóa của backend.

## 4. TikTok Shop

TikTok Shop là ứng dụng và bộ token riêng. Mở [TikTok Shop Partner Center](https://partner.tiktokshop.com/) và làm theo [Developer onboarding](https://partner.tiktokshop.com/docv2/page/developer-onboarding).

1. Tạo TikTok Shop App/Service trong **App & Service**.
2. Tạo **Development Shop** để kiểm thử theo [Seller Center Development Shops](https://partner.tiktokshop.com/docv2/page/seller-center-development-shops).
3. Trong **Manage API**, chỉ bật phạm vi tối thiểu: thông tin shop, sản phẩm, đơn hàng; bật fulfillment/refund khi LIVENTO thực sự dùng.
4. Đặt Redirect URL: `https://livento.vercel.app/platforms/oauth/callback`.
5. Sao chép App Key, App Secret và Service ID vào backend secret manager.
6. Đặt:

```dotenv
TIKTOK_SHOP_APP_KEY=<APP_KEY>
TIKTOK_SHOP_APP_SECRET=<APP_SECRET>
TIKTOK_SHOP_SERVICE_ID=<SERVICE_ID>
TIKTOK_SHOP_APP_APPROVED=false
TIKTOK_SHOP_WEBHOOK_CONFIGURED=false
```

7. Trong Studio, chọn **TikTok Shop** và kết nối development shop. LIVENTO đổi code ở backend, ký HMAC-SHA256 để xác minh danh sách shop và mã hóa token; `shop_cipher` không được trả về frontend.
8. Gửi app review. Sau khi được duyệt mới đặt `TIKTOK_SHOP_APP_APPROVED=true`.
9. Cấu hình webhook theo [TikTok Shop webhook guide](https://partner.tiktokshop.com/docv2/page/configuration-guide) sau khi bộ xác minh chữ ký production được kích hoạt; không bật cờ chỉ vì URL nhận được HTTP 200.

## 5. YouTube Live

1. Mở [Google Cloud API Library cho YouTube Data API v3](https://console.cloud.google.com/apis/library/youtube.googleapis.com), chọn đúng project và bấm **Enable**.
2. Mở [OAuth consent screen](https://console.cloud.google.com/apis/auth/branding), khai báo tên ứng dụng, domain và người dùng thử.
3. Mở [Credentials](https://console.cloud.google.com/apis/credentials), tạo OAuth Client loại **Web application**.
4. Thêm Authorized JavaScript origin: `https://livento.vercel.app`.
5. Thêm Authorized redirect URI: `https://livento.vercel.app/platforms/oauth/callback`.
6. Lưu Client ID/Secret vào backend bằng `GOOGLE_CLIENT_ID` và `GOOGLE_CLIENT_SECRET`.
7. Bật livestream cho kênh trong [YouTube Studio](https://studio.youtube.com/) và chờ kích hoạt nếu đây là lần đầu.
8. Trong Studio LIVENTO, kết nối YouTube. LIVENTO xin quyền `youtube.force-ssl` để quản lý broadcast/stream/chat và lưu refresh token đã mã hóa.
9. Lấy RTMPS endpoint chính thức từ YouTube Studio và lưu đích phát qua Destination Vault.
10. WebSub dùng [YouTube push notifications](https://developers.google.com/youtube/v3/guides/push_notifications) và `YOUTUBE_WEBHOOK_SECRET`.

## 6. Facebook Page và Facebook Live

1. Mở [Meta Apps](https://developers.facebook.com/apps/) và tạo app phù hợp cho doanh nghiệp.
2. Thêm **Facebook Login for Business**, **Webhooks** và sản phẩm/quyền Live Video cần thiết.
3. Thêm Valid OAuth Redirect URI: `https://livento.vercel.app/platforms/oauth/callback`.
4. Điền App Domains và URL: `livento.vercel.app`, `https://livento.vercel.app/bao-mat`, `https://livento.vercel.app/dieu-khoan`.
5. Xin các quyền Page đang dùng: `business_management` (để thấy Page thuộc Business Portfolio), `pages_show_list`, `pages_read_engagement`, `pages_read_user_content`, `pages_manage_metadata`, `pages_manage_posts`; chỉ xin thêm quyền khi đã có chức năng và video demo.
6. Gửi [Meta App Review](https://developers.facebook.com/docs/app-review/) kèm tài khoản test và video end-to-end.
7. Chọn Graph API version còn được Meta hỗ trợ rồi đặt rõ trong `FACEBOOK_GRAPH_API_VERSION`.
8. Lưu `FACEBOOK_APP_ID`, `FACEBOOK_APP_SECRET`, `FACEBOOK_GRAPH_API_VERSION`, `FACEBOOK_WEBHOOK_VERIFY_TOKEN` trong backend secret manager.
9. Trong Studio LIVENTO, kết nối Facebook. LIVENTO đổi long-lived user token ở backend, lấy các Page người dùng quản lý và mã hóa Page token theo từng Page.
10. Chỉ đặt `FACEBOOK_LIVE_APP_REVIEW_APPROVED=true` và `FACEBOOK_LIVE_RTMP_ENABLED=true` sau khi quyền LIVE/Page đã được duyệt và test page phát thành công.
11. Cấu hình callback Facebook trên backend và verify token trong [Graph API Webhooks](https://developers.facebook.com/docs/graph-api/webhooks/).
12. Với mỗi phiên Facebook, lưu đúng LiveVideo ID vào
    `stream_sessions.external_session_id`; không dùng Page ID, post ID hoặc giá trị
    do trình duyệt gửi thay thế.
13. Giữ `FACEBOOK_COMMENT_COLLECTOR_ENABLED=false` và
    `FACEBOOK_COMMENT_APP_REVIEW_APPROVED=false` tới khi Page token, quyền đọc
    engagement, Graph API version và LiveVideo ID đã được thử trên môi trường
    staging. Sau khi Meta duyệt đúng quyền, đặt approval thành `true`, bật collector
    và kiểm tra `/readyz`.
14. Xác minh bình luận mới đi qua Inbox → moderation → KOL AI; bình luận cũ hơn
    history grace, LiveVideo ID sai và tài khoản mất quyền không được route.

## 7. Twitch

1. Mở [Twitch Developer Console](https://dev.twitch.tv/console/apps) và đăng ký application.
2. Thêm OAuth Redirect URL: `https://livento.vercel.app/platforms/oauth/callback`.
3. Lấy Client ID và tạo Client Secret.
4. Lưu `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET`, `TWITCH_EVENTSUB_SECRET` ở backend.
5. Trong Studio LIVENTO, kết nối Twitch. LIVENTO xin scope đọc stream key và chat, gồm `user:read:chat`, `user:bot`, `channel:bot`; token/refresh token chỉ nằm trong backend.
6. Chạy migration 000034, đặt callback HTTPS:443, rồi bật `TWITCH_EVENTSUB_MANAGER_ENABLED=true`. Backend tự lấy app token, tạo EventSub và bind subscription ID vào đúng phiên; không tạo subscription thủ công ngoài hệ thống.
7. Theo dõi challenge/notification; callback không khớp binding phải trả 503 và tuyệt đối không route sang tenant khác.
8. Chỉ lưu RTMPS URL/stream key lấy từ tài khoản Twitch vào Destination Vault.

## 8. Instagram, Shopee Live, LazLive và các kênh cần đối tác

### Instagram

1. Quản lý app tại [Meta Apps](https://developers.facebook.com/apps/) và đọc [Instagram Platform](https://developers.facebook.com/docs/instagram-platform/).
2. Liên kết tài khoản Instagram chuyên nghiệp với Facebook Page theo yêu cầu của Meta.
3. Kiểm tra Live Producer trong chính tài khoản. Nếu được cấp URL/key, nhập một lần qua Destination Vault.
4. Không bật cờ phê duyệt Instagram nếu tài khoản chưa thực sự có quyền.

### Shopee Live

1. Đăng ký tại [Shopee Open Platform](https://open.shopee.com/).
2. Tạo app seller/partner theo thị trường Việt Nam, khai báo callback và push URL backend.
3. Xin Shopee cấp quyền Live/RTMP riêng. Open Platform cho sản phẩm/đơn hàng không đồng nghĩa với quyền Shopee Live.
4. Chỉ sau khi được cấp mới đặt `SHOPEE_LIVE_PARTNER_APPROVED=true` và `SHOPEE_LIVE_RTMP_ENABLED=true`.

### LazLive

1. Đăng ký tại [Lazada Open Platform](https://open.lazada.com/).
2. Tạo LazOP app và seller authorization cho sản phẩm/đơn hàng.
3. Liên hệ Lazada để xin LazLive/RTMP nếu chức năng không xuất hiện trong app.
4. Chỉ sau khi được cấp mới đặt `LAZADA_LIVE_PARTNER_APPROVED=true` và `LAZADA_LIVE_RTMP_ENABLED=true`.

### LinkedIn Live, X và Kick

- LinkedIn: làm theo [LinkedIn Live Video API](https://learn.microsoft.com/linkedin/marketing/community-management/shares/live-video-api/) và chỉ bật sau xét duyệt.
- X: tạo project tại [X Developer Portal](https://developer.x.com/en/portal/dashboard); Live/Media Studio có thể cần chương trình đối tác.
- Kick: tạo app theo [Kick Developer documentation](https://docs.kick.com/) và dùng RTMP được cấp trong tài khoản.

## 9. Zalo OA

Zalo dùng cho tư vấn, nội dung và tương tác OA; không giả định có API tạo livestream tương đương TikTok/YouTube.

1. Mở [Zalo for Developers](https://developers.zalo.me/) và tạo app.
2. Tạo/kiểm tra Official Account tại [Zalo OA](https://oa.zalo.me/).
3. Liên kết app với OA, cấu hình webhook HTTPS và quyền tối thiểu theo [Zalo Developers documentation](https://developers.zalo.me/docs/).
4. Lưu `ZALO_APP_ID`, `ZALO_APP_SECRET`, `ZALO_OA_WEBHOOK_SECRET` trong backend secret manager.
5. Dùng Zalo OA để nhận tư vấn/chăm sóc và chia sẻ link phiên từ TikTok, Facebook hoặc YouTube.

## 10. Kiểm tra trước mỗi phiên production

1. Catalog trong Studio hiển thị **Đã kết nối** cho đúng tài khoản/Page/shop.
2. Token encryption key và state secret nằm trong secret manager; không có secret trong Git hoặc Vercel frontend.
3. App review/partner flags phản ánh đúng phê duyệt thật.
4. Mỗi RTMP host nằm trong allowlist và đích phát chỉ hiển thị URL đã che.
5. Webhook từ sandbox/test account vượt qua signature verification, chống trùng và tenant routing.
6. Tạo phiên thử riêng tư/không công khai, kiểm tra hình, tiếng, chat, moderation, AI response và dừng egress.
7. Kiểm tra emergency stop và xác nhận không còn egress chạy sau khi kết thúc.
8. Xem audit log, số người xem, bình luận, chi phí AI và lỗi từng nền tảng trong Studio.

## 11. Những việc không được làm

- Không dùng API không chính thức, cookie tài khoản hoặc công cụ lấy stream key trái phép.
- Không bật `*_APPROVED=true` khi chỉ mới tạo app.
- Không dùng chung token TikTok Shop seller/creator; không dùng token TikTok Login Kit cho TikTok Shop.
- Không trả access token, refresh token, Page token hoặc stream key cho frontend.
- Không chấp nhận callback ngoài `PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS`.
- Không thêm wildcard rộng vào `BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES`.
