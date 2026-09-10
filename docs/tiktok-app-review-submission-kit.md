# LIVENTO TikTok App Review Submission Kit

Ngày chuẩn bị: 2026-07-23

Tài liệu này dùng để điền thủ công TikTok Developer Portal cho app LIVENTO.
Không lưu Client secret, access token, refresh token hoặc TikTok stream key
trong tài liệu, ảnh chụp hay video review.

## 0. Việc phải làm trước tiên

Client secret đã xuất hiện trong ảnh chụp màn hình. Hãy rotate/reset secret
trên TikTok Developer Portal trước khi cấu hình backend hoặc quay video.

Không submit app khi:

- website production chưa truy cập công khai bằng HTTPS;
- Website URL, Terms URL hoặc Privacy URL trả lỗi;
- trang pháp lý vẫn ghi là bản dự thảo;
- OAuth callback chưa hoạt động end-to-end;
- video review chưa chứng minh toàn bộ product và scope đã chọn.

## 1. Cấu hình đề xuất cho lần review đầu

Lần review đầu chỉ xin quyền cần thiết cho kết nối tài khoản:

- Product: `Login Kit`
- Scope: `user.info.basic`
- Platform: `Web`

`user.info.basic` cho phép LIVENTO đọc `open_id`, avatar và display name của
tài khoản đã tự nguyện cấp quyền.

Không thêm trong lần đầu:

- `user.info.profile`
- `user.info.stats`
- `video.list`
- `video.upload`
- `video.publish`
- Content Posting API

Backend LIVENTO hiện chỉ cần dữ liệu thuộc `user.info.basic`. Content Posting
API cần một màn hình export tuân thủ đầy đủ UX của TikTok và một video review
riêng. TikTok LIVE/RTMP là luồng partner/official stream credential riêng;
Login Kit hoặc Content Posting API không tự cấp quyền phát LIVE.

## 2. Nội dung điền App details

### App icon

Upload:

`docs/tiktok-review-assets/livento-tiktok-app-icon-1024.png`

Thông số: PNG, 1024 x 1024 px, nhỏ hơn 5 MB.

### App name

```text
LIVENTO
```

### Category

Ưu tiên chọn `Business`. Nếu portal không có lựa chọn này, chọn mục gần nhất
với `Productivity` hoặc `Business Tools`. Không chọn Entertainment hoặc Games.

### Description

109 ký tự, nằm trong giới hạn 120 ký tự:

```text
Livento is an AI-assisted livestream operations platform for retailers, brands, and authorized creator teams.
```

### Terms of Service URL

```text
https://livento.vercel.app/dieu-khoan
```

### Privacy Policy URL

```text
https://livento.vercel.app/bao-mat
```

### Platform

Chỉ chọn:

```text
Web
```

Không chọn Desktop, Android hoặc iOS cho tới khi các ứng dụng tương ứng đã
thực sự được phát hành và có thể quay demo.

### Website URL

Khuyến nghị dùng trang mô tả sản phẩm đầy đủ, không dùng trang đăng nhập:

```text
https://livento.vercel.app/san-pham
```

Domain trong video review phải trùng với domain khai báo tại đây. Footer của
trang phải hiển thị trực tiếp link Điều khoản và Chính sách bảo mật.

## 3. Login Kit

### Redirect URI

```text
https://livento.vercel.app/tiktok/oauth/callback
```

Redirect URI phải:

- dùng HTTPS;
- là URL tuyệt đối và tĩnh;
- không có query string;
- không có fragment `#`;
- khớp chính xác với `TIKTOK_REDIRECT_URI` trong backend.

Vercel production environment phải có:

```dotenv
VITE_LIVENTO_API_BASE_URL=https://<PUBLIC_BACKEND_DOMAIN>/api/v1
```

Backend tương ứng phải dùng:

```dotenv
TIKTOK_REDIRECT_URI=https://livento.vercel.app/tiktok/oauth/callback
TIKTOK_SCOPES=user.info.basic
```

Không đặt `TIKTOK_CLIENT_SECRET` trong Vercel frontend environment. Secret chỉ
được cấu hình trên backend.

### Scope

Chỉ thêm:

```text
user.info.basic
```

Nếu portal hiển thị Display API như một product phụ thuộc để đọc hồ sơ cơ bản,
chỉ bật phần User Info cần cho `user.info.basic`; không thêm `video.list`.

## 4. URL properties

App tạo sau ngày 2024-09-09 phải xác minh quyền sở hữu cho:

- Website/Web URL;
- Terms of Service URL;
- Privacy Policy URL.

Thao tác:

1. Chọn Production.
2. Nhấn `URL properties`.
3. Dùng `Domain` nếu sở hữu custom domain.
4. Nếu dùng URL dạng `*.vercel.app`, dùng `URL prefix`.
5. Tải signature file TikTok cung cấp.
6. Đặt file đúng tên vào `../Livento-Web/apps/studio/public/`, deploy lại.
7. Mở URL signature bằng trình duyệt và xác nhận nhận đúng file, không bị
   rewrite thành `index.html`.
8. Quay lại portal và nhấn Verify.

Với domain Vercel, ưu tiên verify bằng `URL prefix`:

```text
https://livento.vercel.app/
```

## 5. Nội dung App review để copy/paste

Nội dung dưới đây dành cho cấu hình chỉ có Login Kit và
`user.info.basic`:

```text
LIVENTO is a multi-tenant web platform for retailers and brands to manage AI-assisted livestream operations. We use TikTok Login Kit so an authenticated workspace user can connect an authorized TikTok creator account. The user clicks “Connect TikTok” in the Integration Hub, is redirected to TikTok’s consent screen, and grants user.info.basic. TikTok returns an authorization code to our HTTPS callback. Our backend validates the signed state, exchanges the code server-side, stores tokens only on the server, and retrieves only open_id, avatar, and display name. The connected account is displayed in the workspace so the operator can verify or disconnect it. Client secrets and user tokens are never exposed to the browser or AI runtime. This submission does not request automatic posting or TikTok LIVE publishing.
```

Không dùng đoạn này nếu đã thêm `video.publish`, Content Posting API hoặc scope
khác. Mỗi product/scope đã chọn phải được giải thích và quay demo đầy đủ.

## 6. Kịch bản video review

Tên gợi ý:

```text
LIVENTO TikTok Login Kit - End-to-End Web Integration (Sandbox)
```

Định dạng: MP4 hoặc MOV, tối đa 50 MB mỗi file.

Lần review đầu phải dùng Sandbox:

1. Mở website bằng đúng domain đã khai báo.
2. Hiển thị trang sản phẩm LIVENTO và footer có Điều khoản/Bảo mật.
3. Đăng nhập bằng tài khoản demo reviewer; không để lộ mật khẩu.
4. Mở `Studio` -> `Nền tảng` -> `TikTok`.
5. Nhấn `Connect TikTok`.
6. Hiển thị chuyển hướng sang màn hình consent chính thức của TikTok.
7. Cho thấy app name `LIVENTO` và quyền hồ sơ cơ bản.
8. Đăng nhập bằng Sandbox target user rồi chấp thuận.
9. Cho thấy callback quay về cùng domain LIVENTO.
10. Cho thấy trạng thái kết nối thành công, display name và avatar.
11. Cho thấy thao tác disconnect/revoke nếu giao diện đã hỗ trợ.

Trong video:

- không mở trang Credentials;
- không hiện Client secret, access token, refresh token hoặc stream key;
- không mở DevTools/network payload;
- che authorization `code` nếu thanh địa chỉ hiển thị query;
- không demo Content Posting hoặc LIVE nếu hai product đó không được chọn.

## 7. Sandbox và Production

1. Chuyển sang Sandbox.
2. Thêm target TikTok test user.
3. Cấu hình Login Kit, redirect URI và `user.info.basic`.
4. Hoàn thành OAuth end-to-end với target user.
5. Quay video trong Sandbox.
6. Chuyển sang Production.
7. Dùng `Import` để nhập cấu hình Sandbox vào Production Draft nếu portal cho
   phép.
8. Kiểm tra lại URL properties, app details, products và scopes.
9. Save.
10. Chỉ nhấn `Submit for review` khi toàn bộ checklist bên dưới đạt.

## 8. Checklist trước Submit

- [ ] Client secret đã được rotate sau khi bị lộ.
- [ ] Domain production phân giải DNS và có HTTPS hợp lệ.
- [ ] Website URL không phải trang login hoặc trang placeholder.
- [ ] Footer hiển thị link Điều khoản và Bảo mật.
- [ ] Điều khoản không còn nhãn “bản dự thảo”.
- [ ] Chính sách bảo mật không còn nhãn “bản dự thảo”.
- [ ] Có tên pháp nhân/chủ thể vận hành, ngày hiệu lực và email liên hệ thật.
- [ ] Chính sách bảo mật mô tả dữ liệu TikTok, mục đích, lưu trữ, xóa dữ liệu,
      thu hồi quyền và nhà cung cấp phụ trợ.
- [ ] URL properties đã verify.
- [ ] Redirect URI khớp tuyệt đối giữa Portal và backend.
- [ ] Product chỉ có Login Kit.
- [ ] Scope chỉ có `user.info.basic`.
- [ ] Sandbox target user đã authorize thành công.
- [ ] Video cho thấy đầy đủ luồng end-to-end.
- [ ] Video không để lộ credential hoặc token.
- [ ] Nội dung App review khớp đúng những gì video thể hiện.

## 9. Hồ sơ riêng cho Content Posting và TikTok LIVE

Chỉ tạo revision tiếp theo sau khi Login Kit được duyệt.

Content Posting API cần:

- scope `video.publish` hoặc `video.upload` đúng use case;
- Query Creator Info trước mỗi lượt đăng;
- hiển thị nickname tài khoản đích;
- privacy options lấy trực tiếp từ TikTok và không chọn mặc định;
- comment/duet/stitch đúng capability của creator;
- commercial-content disclosure;
- xác nhận Music Usage;
- cờ AI-generated content khi nội dung do AI tạo;
- xác minh domain/URL prefix của media khi dùng `PULL_FROM_URL`;
- video review riêng cho toàn bộ luồng.

TikTok LIVE cần partner approval hoặc official RTMP/RTMPS URL và stream key.
Không mô tả Login Kit hay `video.publish` như quyền tạo LIVE room.
