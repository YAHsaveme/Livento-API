# Kế hoạch tích hợp TikTok và đa nền tảng cho Livento

Ưu tiên hiện hành từ 21/09/2026 đã chuyển sang [kế hoạch Facebook](facebook-platform-integration-plan.vi.md) theo yêu cầu người dùng. Tài liệu này được giữ làm lịch sử và tham chiếu đa nền tảng; không dùng để mở rộng scope TikTok trong đợt Facebook.

## Mục tiêu và phạm vi

Livento phải giúp doanh nghiệp kết nối tài khoản được ủy quyền, chuẩn bị nội dung với KOL AI, phát tới kênh đủ điều kiện, tiếp nhận tương tác, đồng bộ nghiệp vụ bán hàng và xem kết quả có nguồn dữ liệu rõ ràng. Mỗi năng lực backend cần có giao diện theo vai trò hoặc trạng thái tự động hóa mà khách hàng có thể kiểm tra. Chỉ có adapter hoặc dòng trong catalog chưa đủ chứng minh một tích hợp hoạt động.

Phạm vi triển khai là Livento-API và Livento-Web. Repository `ai-livestream-commerce-vn` giữ nguyên. Mọi thay đổi hợp đồng AI phải được hấp thụ tại adapter, DTO, kiểm thử tương thích và giao diện của Livento. Không thay mô hình, inference hoặc pipeline AI trong chương trình này.

Mốc nghiên cứu là ngày 11/09/2026. Trạng thái triển khai dưới đây dựa trên mã nguồn đọc trực tiếp trong hai checkout, không phải kết quả thử với tài khoản nền tảng thật. Thông tin quyền ứng dụng, thị trường được duyệt và kết quả canary production vẫn cần bằng chứng từ portal và môi trường được phép. Danh mục nguồn phân biệt tài liệu chính thức, tài liệu bên cung cấp độc lập và nội dung chưa truy cập đủ.

## Định nghĩa hoàn thành

Một năng lực chỉ hoàn thành khi có đủ: tài liệu nguồn và phiên bản; adapter thực thi; xác thực và quyền đúng tenant; lưu trữ/vòng đời dữ liệu; API và OpenAPI; giao diện hoặc hoạt động tự động quan sát được; kiểm thử tích hợp; bằng chứng tài khoản thật khi cần; hướng dẫn cấu hình, giám sát và khôi phục. Trạng thái đề xuất gồm `planned`, `implemented`, `verified_fixture`, `requires_approval`, `verified_live`, `not_applicable` và `unverified_source`. Không gộp các trạng thái này thành một cờ “đã tích hợp”.

“Đầy đủ API” được quản lý bằng danh mục năng lực theo từng sản phẩm, thị trường và quyền được nhà cung cấp cấp. Các API research, game, mini drama, quảng cáo, bán hàng và LIVE có mục đích khác nhau; không xin mọi scope vào một ứng dụng khách hàng. Mục không phù hợp phải có lý do và điều kiện mở lại, không bị bỏ khỏi danh mục. Một adapter mới phải đi xuyên suốt backend, UI, dữ liệu và vận hành trước khi chuyển ưu tiên sang nền tảng tiếp theo.

## Hiện trạng kiến trúc đã xác minh

| Thành phần | Mã nguồn hiện có | Hệ quả cho triển khai |
|---|---|---|
| Livento-API | Go workspace gồm 13 service và module pkg; PostgreSQL, Redis, Kafka, LiveKit và analytics | Tiếp tục mở rộng service sở hữu nghiệp vụ; tránh tạo lại hạ tầng tương đương |
| Platform connector | `cmd/platform-connector-service`, `pkg/tiktok`, `pkg/platformwebhooks` | Đã có OAuth TikTok; generic OAuth YouTube, Facebook Page, Twitch và TikTok Shop; token encryption, Destination Vault, comment inbox |
| Luồng phát | Stream-service, AI connector, LiveKit egress, kiểm tra egress ACTIVE trong Studio | Media đi từ AI/LiveKit tới ingest chính thức. Kết nối OAuth chưa chứng minh đủ điều kiện phát |
| Studio | `Livento-Web/apps/studio`, React/Vite/TypeScript/SCSS | Đây là ứng dụng khách hàng đầy đủ đang dùng; triển khai UI tại đây trước |
| Site | `Livento-Web/apps/site`, Next.js shell | Không coi callback chỉ khai báo trong catalog route là đã có route hoạt động |
| Hợp đồng | API OpenAPI, Web contracts, snapshot AI | Mỗi thay đổi phải cập nhật hợp đồng và kiểm tra route qua gateway |
| Vận hành AI | `/van-hanh-ai` phục vụ platform operator | Không thay thế màn hình TikTok dành cho người bán và không cấp mặc nhiên cho workspace owner |

Các đường dẫn cần giữ làm điểm bắt đầu: `internal/usecase/tiktok.go`, `provideroauth/tiktok_shop.go`, `usecase/webhook_processor.go`, `repository/postgres_claim_webhook_event.go`, `usecase/integration_definitions.go`; Web có `src/api/platforms.ts`, `components/PlatformPanel.tsx`, `site/tiktok/TikTokOAuthCallbackPage.tsx` và `features/studio-actions/platforms.ts`.

## Phân loại sản phẩm TikTok

| Nhóm | Công dụng đã có tài liệu | Quyết định cho Livento |
|---|---|---|
| Login Kit / OAuth | Cấp quyền tài khoản, token, refresh và revoke | Nền tảng kết nối; lưu tenant, actor, app và granted scopes riêng |
| Display API | Hồ sơ và video của tài khoản theo scopes | Đồng bộ hồ sơ, thư viện nội dung và số liệu mà API thực sự trả |
| Content Posting | Video direct post, upload qua inbox, photo post và trạng thái | Xây màn hình xuất bản, xác nhận người dùng, tiến trình và lịch sử |
| TikTok for Business | Authentication, campaign, reporting, Business Center và các nhóm theo portal | Adapter và tài khoản quảng cáo riêng; không dùng Login Kit token thay Business token |
| TikTok Shop | Seller authorization, sản phẩm, tồn kho, đơn hàng, vận chuyển, hậu mãi, tài chính, analytics và event API theo quyền | Nhánh bán hàng độc lập, có shop identity và reconciliation |
| LIVE media | Ingest/stream key theo quyền tài khoản hoặc chương trình được TikTok chấp nhận | Phát qua Destination Vault và LiveKit; mở tự động tạo room/key chỉ khi có hợp đồng được xác minh |
| LIVE analytics | Shop LIVE performance theo shop và tài khoản đủ quyền | Là dữ liệu phân tích, không suy ra có quyền tạo phiên hoặc lấy key |
| Minis / monetization | API thanh toán và subscription cho Minis | Tách khỏi TikTok Shop order; chỉ bật khi sản phẩm Minis áp dụng |
| Research API | Công cụ cho nhà nghiên cứu đáp ứng điều kiện | Không dùng làm backend dữ liệu thương mại cho người bán |
| Commercial Content API | Truy vấn dữ liệu nội dung/quảng cáo phục vụ nghiên cứu | Phân biệt với API quản lý và mua quảng cáo |
| Data Portability | Chuyển bản sao dữ liệu người dùng ở khu vực được hỗ trợ | Không thay thế chat LIVE hoặc webhook vận hành cửa hàng |
| Share Kit, embeds, Mini Games, Mini Dramas, GO | Các sản phẩm có vòng đời và điều kiện riêng | Ghi nhận trong danh mục mở rộng; xây theo mục tiêu sản phẩm cụ thể, không coi là yêu cầu để phát LIVE |

Danh mục chính thức và scopes: [Developer overview](https://developers.tiktok.com/doc/overview/), [Scopes Reference](https://developers.tiktok.com/docs/en/tiktok-api-scopes). Research có điều kiện sử dụng riêng, xem [Research FAQ](https://developers.tiktok.com/docs/en/research-api-faq). Portability hiện mô tả người dùng EEA/UK tại [trang sản phẩm](https://developers.tiktok.com/products/data-portability-api/). SDK chính thức Business cung cấp Java, Python và JavaScript; đó là nguồn đối chiếu hợp đồng, không phải lý do thêm một runtime mới vào backend Go: [TikTok Business API SDK](https://github.com/tiktok/tiktok-business-api-sdk).

### OAuth và quyền thực tế

API token TikTok sử dụng `/v2/oauth/token/`, revoke tại `/v2/oauth/revoke/`. Token refresh có thể được chạy ở backend; khi nhà cung cấp trả refresh token mới, phải thay thế nguyên tử cùng thông tin hết hạn. Dùng `expires_in` và `refresh_expires_in` từ phản hồi, không dùng thời hạn cố định cho mọi sản phẩm TikTok. [User Access Token Management](https://developers.tiktok.com/docs/en/oauth-user-access-token-management).

Thiết kế Livento cần tách configured scopes khỏi granted scopes của từng connection. Quyền đăng bài phải xét đúng tài khoản active; trạng thái hết hạn, bị thu hồi hoặc tài khoản khác nền tảng phải đóng hành động. OAuth state phải ràng buộc tenant, actor, redirect URI, expiry và nonce; callback cần cơ chế dùng một lần ở server. Có state ký nhưng bỏ kiểm tra khi thiếu secret là hành vi không chấp nhận được.

### Content Posting và giao diện bắt buộc

Luồng nghiệp vụ: chọn tài khoản, lấy creator info mới, chọn nội dung, xem trước, nhập caption, chọn quyền riêng tư, thiết lập tương tác, khai báo nội dung thương mại/AI, xác nhận rồi gửi. Không chọn sẵn quyền riêng tư; option phải đến từ creator info. Phải tôn trọng giới hạn thời lượng và các tương tác bị tắt. Gửi media chỉ sau xác nhận; hiển thị trạng thái xử lý sau khi gửi. [Content Sharing Guidelines](https://developers.tiktok.com/docs/en/content-sharing-guidelines).

Các hợp đồng chính gồm `POST /v2/post/publish/creator_info/query/`, `/v2/post/publish/video/init/`, `/v2/post/publish/content/init/`, `/v2/post/publish/inbox/video/init/` và `/v2/post/publish/status/fetch/`. Video trên server dùng nguồn URL thuộc domain/prefix đã xác minh; upload từ thiết bị cần xử lý file/chunk và URL upload đúng hợp đồng. `is_aigc` là trường có tài liệu cho video AI. App chưa audit có hạn chế nội dung riêng tư. [Direct Post](https://developers.tiktok.com/docs/en/content-posting-api-reference-direct-post), [Photo](https://developers.tiktok.com/docs/en/content-posting-api-reference-photo-post), [Get Started](https://developers.tiktok.com/docs/en/content-posting-api-get-started).

Một lần nhấn đăng phải có command ID Livento, binding tenant/connection và payload fingerprint. Lưu publish ID trước khi theo dõi. Khi upstream timeout chưa rõ đã nhận hay chưa, UI thể hiện “chưa xác định”, không tự đăng lại. ID nền tảng lớn phải đi qua JSON dưới dạng chuỗi ở API Livento để tránh mất độ chính xác của JavaScript.

### Webhook TikTok

Developer webhooks và Shop webhooks là hai giao thức khác nhau. Developer webhook dùng `TikTok-Signature`, HMAC-SHA256 trên timestamp cùng raw body; TikTok mô tả giao ít nhất một lần và retry tối đa 72 giờ khi không nhận HTTP 200. Vì vậy inbox phải chống trùng và ACK nhanh sau khi ghi nhận bền vững. [Verification](https://developers.tiktok.com/doc/webhooks-verification/), [Webhook Overview](https://developers.tiktok.com/docs/en/webhooks-overview).

Danh mục cần xử lý gồm thu hồi quyền, các event Minis đang dùng, các event Content Posting và những event mới theo sản phẩm. Content Posting có `post.publish.failed`, `post.publish.complete`, `post.publish.inbox_delivered`, `post.publish.publicly_available`, và tên được tài liệu ghi là `post.publish.no_longer_publicaly_available`. Giữ nguyên tên wire contract kể cả lỗi chính tả; không nhầm với event Video Kit cũ. [Get Post Status](https://developers.tiktok.com/docs/en/content-posting-api-reference-get-video-status), [Developer Events](https://developers.tiktok.com/doc/webhooks-events/).

### TikTok Shop

Shop yêu cầu model riêng gồm app, seller, region, shop ID và shop cipher. Adapter đã giữ shop cipher, seller open ID, region và từ chối shop thiếu định danh. Các API nghiệp vụ Shop và quy trình đồng bộ subscription vẫn đang triển khai. Chữ ký request API phải được xây từ method/path/query/body đúng hướng dẫn, không dùng lại chữ ký webhook. [Sign your API request](https://partner.tiktokshop.com/docv2/page/sign-your-api-request).

Event API có GET/PUT/DELETE `/event/202309/webhooks`; scope và shop binding phải được kiểm tra theo endpoint. Có thể tự đối chiếu subscription mong muốn với cấu hình thực tế sau seller authorization. Không thay callback ngoài domain Livento được cấu hình. [Get Shop Webhooks](https://partner.tiktokshop.com/docv2/page/get-shop-webhooks), [Update Shop Webhook](https://partner.tiktokshop.com/docv2/page/update-shop-webhook).

Webhook Shop xác minh `Authorization` bằng HMAC-SHA256 của app key cộng raw request body. Event type cấu hình và trường type số trong delivery cần được đối chiếu với tài liệu từng topic. Lưu payload chưa hỗ trợ để bổ sung parser; đừng gán mọi event thành đơn hàng hoặc bình luận. API reconciliation vẫn cần để bù sự kiện trễ/mất. [Shop Webhooks Overview](https://partner.tiktokshop.com/docv2/page/tts-webhooks-overview).

Shop có LIVE analytics ở `/analytics/202509/shop_lives/performance` và `/analytics/202509/shop_lives/overview_performance` với scope `data.shop_analytics.public.read`. API list mô tả giới hạn dữ liệu room ID cho official creator account của chính seller. Đây không phải hợp đồng lấy ingest key. [LIVE Performance List](https://partner.tiktokshop.com/docv2/page/get-shop-live-performance-list-202509), [LIVE Performance Overview](https://partner.tiktokshop.com/docv2/page/get-shop-live-performance-overview-202509).

### TikTok LIVE và AI

Có đường phát media trong Livento nhưng chưa có bằng chứng app Livento được cấp API tạo room hoặc lấy stream key tự động. Cần xác minh trực tiếp sản phẩm LIVE/đối tác, tài khoản, thị trường và điều khoản sử dụng AI. Cờ env do operator bật chỉ là cấu hình nội bộ. Không biến thành chứng nhận từ TikTok.

Preflight cần độc lập: quyền kênh, destination còn hiệu lực, nguồn media/LiveKit room, audio/video track, khả năng nhận tương tác, kiểm duyệt, ngân sách và chính sách AI của chương trình được dùng. Nếu một phần chưa sẵn sàng, UI nêu thao tác cụ thể. Đường phát có điều kiện: AI hiện hữu → LiveKit → stream-service → Destination Vault → RTMPS chính thức. Bình luận đi qua adapter được phép → durable inbox → moderation → AI connector. Không coi thông điệp mô phỏng là bằng chứng có comment TikTok thật.

## Tiến độ triển khai và bằng chứng ngày 11/09/2026

| Phần việc | Kết quả hiện có | Giới hạn còn lại |
|---|---|---|
| OAuth và quyền | State bắt buộc; sai nền tảng/tenant bị chặn; kiểm tra quyền đã cấp cho tài khoản; đường OAuth Shop đúng domain | Đã đồng bộ scope sau refresh và chặn ghi token từ snapshot cũ; đã có nonce ledger PostgreSQL dùng một lần; đã có transaction advisory lock cho refresh đa replica theo tenant/account |
| Direct video | API, OpenAPI, form thư viện video, creator info mới, preview, privacy/disclosure/consent/AIGC, status polling | Mới có giao diện PULL_FROM_URL; domain media cần TikTok xác minh; đã có ledger/lịch sử phân trang và năm Posting webhook; chưa có UI FILE_UPLOAD/photo/inbox |
| Chống gửi lặp ở Web | Khóa bấm đúp, giữ receipt theo tenant/account trong tab, phục hồi sau reload, giữ trạng thái chưa xác định khi timeout | Session storage không thay thế idempotency và publish binding ở backend |
| Webhook TikTok | Worker mặc định bật, claim một event/lần, batch giới hạn, lease 30s, backoff 5s đến 1h, tối đa 12 lần tự xử lý; readiness và shutdown | HTTP callback còn xử lý đồng bộ; các event chưa có projection được giữ trong inbox, không được coi là nghiệp vụ đã đồng bộ |
| Minis | Chỉ cập nhật đơn đã có mapping; không dùng user_openid rỗng để suy ra người bán; khóa tenant/connection/IDs/sandbox; hoàn tiền không bị payment trễ đảo lại | Chưa hoàn thiện tạo prepayment và giao hàng/quyền lợi qua toàn bộ backend/UI; Minis không phải TikTok Shop |
| Thu hồi quyền | Xóa credential không cần giải mã token; xử lý mọi kết nối TikTok của cùng app/user; không ghi đè lần cấp quyền mới hơn | Kết nối cũ thiếu thời điểm cấp quyền dùng created_at; cần tái cấp quyền để có mốc grant chính xác |
| Theo dõi cập nhật | Readiness trả số sự kiện và thời điểm theo đúng tenant/account; Web có phần mở rộng và refresh khi đang xem | Chưa có operator replay/quarantine UI, lịch sử event chi tiết hoặc cảnh báo tự động toàn hệ thống |
| Shop identity | Giữ shop cipher/seller/region; từ chối ID/cipher thiếu; domain seller authorization được kiểm tra | Shop APIs, Event API, commerce, finance và messaging vẫn chưa hoàn tất |

Kiểm chứng đã chạy: gate Test-Repository.ps1 đạt trên 14 module (format, structure, AI contracts, tests, vet, build); sau bổ sung chặn stale token write đã chạy lại test/vet/build connector. Studio đạt 39 kiểm thử, typecheck/build; OpenAPI YAML parse và 14 schema reference TikTok hợp lệ; generated runtime OpenAPI sync đạt. PostgreSQL 16 cục bộ tách biệt đã chạy migrations webhook 000006 và 000033 trong schema mới để kiểm tra lease hết hạn, hai replica tranh một event, thời gian retry, giới hạn lần thử, định danh đơn/sandbox, thứ tự hoàn tiền, thu hồi quyền đến trễ, stale refresh không phục hồi credential đã thu hồi, scope sau refresh và truy vấn activity khác tenant/account. Đây là kiểm thử tích hợp repository, chưa phải chạy toàn bộ môi trường production.

Kiểm tra trình duyệt dùng fixture cục bộ có nhãn mô phỏng, không gọi TikTok thật: 360/390/768/1024/1440px không tràn ngang, vùng chạm lựa chọn tối thiểu 44px; quyền riêng tư ban đầu trống; Duet bị cấm được khóa; paid partnership không dùng SELF_ONLY; sửa caption hủy consent; viewer không có thao tác tài khoản/đăng bài; missing scope và lỗi tải có hướng xử lý; bấm đúp một lần gọi, receipt/unknown outcome giữ qua reload. Phần activity đã kiểm tra refresh và layout ở cùng 5 kích thước, không tràn ngang; summary cao khoảng 49,6px. Video fixture dùng HTTP để xác nhận source không hợp lệ bị chặn. Chưa xác minh upload/post thật, webhook delivery từ TikTok, LIVE canary, gateway E2E hoặc quyền app thực tế.

TikTok Minis mô tả user_openid rỗng trong mẫu callback và yêu cầu lưu cặp order_id/trade_order_id trước thanh toán: [In-App Purchases: TikTok Beans](https://developers.tiktok.com/docs/en/tiktok-minis-in-app-purchases), [Development Stage](https://developers.tiktok.com/docs/en/minis-development-stage). Tài liệu Shop xác định PUT webhook dùng body address và event_type: [Update Shop Webhook](https://partner.tiktokshop.com/docv2/page/update-shop-webhook); seller/shop token cần phân biệt với partner/creator: [API Entity Tags](https://partner.tiktokshop.com/docv2/page/api-entity-tags).

Hướng dẫn vận hành worker: [TikTok webhook recovery](../runbooks/tiktok-webhook-recovery.md). Giao diện và mức tương ứng API được ghi tại Livento-Web `docs/features/tiktok-integration.md`.

## Kiến trúc đích

```mermaid
flowchart LR
  U[Khách hàng và operator] --> W[Livento Web]
  W --> G[Livento API Gateway và RBAC]
  G --> P[Platform connector]
  G --> S[Stream service]
  P --> V[Token và Destination Vault]
  T[TikTok Developer / Shop / Business] --> I[Webhook inbox]
  I --> J[Worker retry và reconciliation]
  J --> P
  P --> T
  J --> K[Canonical events]
  K --> A[AI connector Livento]
  A --> R[AI runtime hiện hữu]
  R --> L[LiveKit]
  S --> L
  V --> S
  L --> T
  K --> D[Analytics projection]
  D --> W
```

Giữ adapter riêng cho Developer, Shop, Business và từng nền tảng khác. `platform` không đủ để chọn app, secret hoặc tenant. Khóa mapping phải gồm provider family, app identity và external account/shop identity. Browser không nhận provider access token, refresh token hay stream key đã lưu.

Webhook receiver chỉ làm giới hạn kích thước, xác minh nguồn, dedupe, resolve binding, ghi durable inbox và trả ACK. Worker có claim lease, `next_attempt_at`, backoff+jitter, retry budget, dead-letter, quarantine event chưa biết, idempotent projection và replay theo role. Tác vụ reconciliation dùng API để chốt trạng thái hiện tại, chống event đến sai thứ tự. Đã bổ sung worker đọc sự kiện TikTok đến hạn và nhận lại lease hết hạn, với backoff có giới hạn. Callback hiện vẫn thử xử lý đồng bộ; ACK ngay sau persist, jitter, giao diện replay và projection Shop vẫn là phần việc còn mở; năm Content Posting events đã chiếu vào ledger.

Không cần thêm data platform mới ngay. Dùng PostgreSQL cho dữ liệu giao dịch, Redis cho phối hợp ngắn hạn/quota, Kafka cho sự kiện và ClickHouse cho projection đã có. Event mang `occurred_at`, `received_at`, provider event ID, tenant, connection, version, currency/unit và nguồn dữ liệu. Order/GMV không được suy ra từ số comment. Không hiển thị 0 khi chưa đồng bộ; hiển thị “Chưa có dữ liệu”.

## Backlog ưu tiên và nghiệm thu

| ID | Công việc | Backend và UI | Điều kiện nghiệm thu |
|---|---|---|---|
| T00 | Chốt quyền app và evidence | Capability theo product/app/account/region; trang trạng thái | Không có quyền chỉ từ env hoặc catalog |
| T01 | OAuth an toàn | State bắt buộc, nonce một lần, tenant/actor/redirect, token rotation | Reject missing/tampered/expired/replayed state; không gọi provider khi cấu hình lỗi |
| T02 | Quyền đăng bài chính xác | Granted scopes và connection active | App có video.publish nhưng user chưa cấp vẫn bị chặn |
| T03 | Account UI hoàn chỉnh | Profile, refresh, revoke, lỗi tải dữ liệu và role | Viewer chỉ đọc; 403/timeout không thành danh sách rỗng giả |
| T04 | Webhook inbox có worker | Claim due jobs, ACK sau persist, retry và dead-letter | Restart sau ACK không mất event; duplicate không tạo tác dụng lặp |
| T05 | Ràng buộc thanh toán Minis | Tenant từ prepayment mapping; khớp cả order ID, trade ID, connection và sandbox | Không tạo đơn từ callback chưa có mapping; không cập nhật khác tenant hoặc đảo trạng thái hoàn tiền |
| T06 | Direct video post | Form đúng creator info, preview, consent, AIGC, status | Không gửi trước xác nhận; lỗi/timeout không đăng trùng |
| T07 | Photo và inbox upload | Adapter, upload/chunk cần thiết, export UI | Phân biệt gửi vào inbox với đã công khai |
| T08 | Lịch sử đăng bài | Publish ID binding, webhook projection, polling bù | Một publish có thể liên kết nhiều post; trạng thái riêng tư/công khai rõ |
| T09 | Display API | Profile/video list/query và pagination | Chỉ dữ liệu đã cấp quyền; UI có empty/error/loading |
| T10 | Shop identity | Lưu shop cipher, seller, region; token lifecycle | Nhiều shop/multiple tenants không lẫn dữ liệu |
| T11 | Shop Event API | Subscription sync, verify, disconnect cleanup | Chỉ topic đã hỗ trợ; hiển thị delivery và processing riêng |
| T12 | Shop catalog | Product/SKU/category/warehouse, pricing/stock | Upsert idempotent, conflict rõ, không oversell vì event trễ |
| T13 | Shop orders | Orders/detail/fulfillment/shipping/returns/refunds | Chuỗi đơn hoàn chỉnh có audit, đơn vị tiền đúng, redaction PII |
| T14 | Shop customer service | Conversation/message theo entitlement | Người dùng kiểm soát auto reply và handoff; không phát sinh spam |
| T15 | Shop finance/analytics | Settlement, reports, LIVE/product performance | Chỉ số có định nghĩa, độ trễ và source; reconciliation đối soát |
| T16 | Business API | Authorization, asset binding, business accounts | Login Kit token không được gửi tới Business API |
| T17 | Business reporting/events | Báo cáo, tracking và quản lý webhook theo quyền | Schema đã đọc; dữ liệu quảng cáo tách khỏi doanh thu shop |
| T18 | Business campaigns/creative | Preview, approval, budgets, commands và audit | Không tự chi quảng cáo khi chưa có budget/hành động được duyệt |
| T19 | Business organic/messaging | Chỉ endpoints sản phẩm thực sự được app cấp | Từng endpoint có schema, quyền và UI theo nghiệp vụ |
| T20 | LIVE chính thức | Preflight, ingest, room/key nếu có quyền, comments | Canary tài khoản thật xác nhận video/audio/comment và emergency stop |
| T21 | Production gate TikTok | E2E, load, observability, rollback | Không gọi fixture PASS là verified_live |
| M01 | YouTube sau TikTok | OAuth + create/bind/transition + chat + metrics | Thử kênh đủ LIVE; quota và reconnect đúng |
| M02 | Facebook | Page OAuth, live video, comments/webhooks | Page/token/review version đúng; signed delivery và canary |
| M03 | Shopee | Seller auth, product/order/stock/push | Scope/market được duyệt; LIVE tách quyền riêng |
| M04 | Lazada | Seller auth, LazOP, push, commerce/IM | Ký và routing region đúng; đối soát đơn và tin nhắn |
| M05 | Zalo | OA auth, nội dung, tương tác, webhook | OA entitlement/consent đúng; liên kết live ngoài nếu phù hợp |
| M06 | Mở rộng khác | Instagram, Twitch, LinkedIn, X, Kick theo catalog | Mỗi nền tảng qua cùng gate; catalog không thay adapter |

Ưu tiên thực hiện T00–T05 trước khi mở rộng thao tác ghi. Sau đó hoàn thiện T06–T09 xuyên suốt API/UI, tiếp tục Shop, Business và LIVE. Không mở phần việc M01–M06 để che việc TikTok còn thiếu. Có thể nghiên cứu quyền các nền tảng đó trong lúc chờ TikTok xét duyệt, nhưng production phải có gate riêng.

## Thiết kế UI/UX

Luồng khách hàng giữ một quyết định chính tại mỗi bước: chọn KOL AI → nội dung/sản phẩm → tài khoản/kênh → kiểm tra → phát. Màn hình “Kênh bán hàng” quản lý kết nối và quyền; “Nội dung TikTok” quản lý xuất bản; “Cửa hàng” quản lý catalog/đơn/tồn; “Kết quả” xem dữ liệu; “Vận hành tích hợp” dành operator điều tra webhook, retry và cấu hình nâng cao.

Kết nối tài khoản, được cấp quyền đăng bài, ingest đã lưu, đang gửi media, người xem đã nhận media và đang nhận sự kiện là trạng thái riêng. Với webhook, hiển thị “Đã cấu hình”, thời điểm nhận gần nhất và kết quả xử lý theo bằng chứng khác nhau. Các tác vụ tự động có trạng thái cuối, lỗi có thể phục hồi và quyền chạy lại. Không đưa secret, JSON kỹ thuật hoặc tên env vào luồng cơ bản của người bán.

Owner/admin thực hiện mutation. Viewer có quyền đọc phù hợp, không thấy nút bấm chắc chắn bị server từ chối. Platform operator có quyền riêng cho replay, credential rotation và app review; owner workspace không được tự thao tác tài nguyên toàn cục. Component có label, focus, bàn phím và trạng thái chờ; kiểm tra thực tế ở 360, 390, 768, 1024 và 1440px, không có overflow ngang, touch target tối thiểu 44px. Không dùng emoji.

## Tự động hóa và thao tác cần người dùng

Có thể tự động: refresh token, kiểm tra scope/eligibility, đồng bộ shop/topic, retry event, polling bù, dedupe, đối soát, kiểm tra media, tiến trình xuất bản, tổng hợp số liệu, cảnh báo tác vụ thất bại và khôi phục retry an toàn. Khi quyền không đủ, hệ thống dừng đúng thao tác và cung cấp đường cấp lại quyền.

Khách hàng hoặc operator vẫn phải hoàn thành consent/OAuth, xác nhận nội dung/quyền riêng tư, xét duyệt app và điều kiện LIVE, chứng minh domain/brand và quyết định ngân sách quảng cáo. Không thể tự tạo một quyền mà TikTok chưa cấp. Automation không tự mua gói, thay quyền hoặc phát công khai chỉ vì tác vụ cấu hình thành công.

## Kiểm thử và vận hành

Test unit phải kiểm tra hành vi âm: tenant khác, token sai nền tảng, chữ ký sai, state thiếu, duplicate/out-of-order, timeout không rõ kết quả, expired lease, rollback và payload mới. Contract tests đối chiếu fixture với tài liệu cụ thể; không tự viết test khẳng định một payload đoán ra. Integration tests chạy PostgreSQL/Redis/Kafka/LiveKit phù hợp, restart worker giữa nhận và xử lý, xác nhận projection và retry.

UI tests cần tài khoản có/không quyền, lỗi tải connection, creator info thay đổi, private option chưa chọn, tương tác bị cấm, disclosure chưa đầy đủ, media quá dài, cancel, double-click và reload giữa upload. Kiểm tra API qua gateway cùng frontend; mock chỉ là fixture có nhãn rõ. Không tạo test cho thay đổi chữ đơn giản khi build và kiểm tra rendering đã đủ.

Chỉ số vận hành đề xuất, cần load test để xác nhận: webhook ACK p95 dưới 1 giây; theo dõi oldest pending event, retries/dead-letter, token refresh failures, publish outcome unknown, quota và LiveKit egress failures. Mục tiêu độ trễ không phải số đo hiện tại. Không log body/token thô; retention và xóa dữ liệu theo loại nghiệp vụ. Kill switch tách từng family/provider; rollback ưu tiên tắt worker/mutation mới trước khi đổi schema dữ liệu.

## Kế hoạch mốc và nguồn lực

| Mốc | Đầu ra | Phụ thuộc |
|---|---|---|
| A — Nền tảng | T00–T05, sửa lỗi và đóng các trường hợp quyền không rõ | Quyền sửa/test hai repo; sandbox cục bộ |
| B — Nội dung TikTok | T06–T09, UI và lịch sử xuất bản | Login/Content Posting app, domain media, account test |
| C — TikTok Shop | T10–T15, nghiệp vụ bán hàng và đối soát | Shop Partner approval, scopes/region và shop test |
| D — Business và LIVE | T16–T20, quảng cáo/organic theo quyền và phát thật | Business app/asset, LIVE program và key/ingest được cấp |
| E — Nghiệm thu TikTok | T21, bằng chứng runtime, release và rollback | Môi trường và tài khoản được phép |
| F — Đa nền tảng | M01–M06 theo thứ tự ưu tiên | Gate TikTok và quyền mỗi nhà cung cấp |

Chưa cam kết ngày hoàn thành khi chưa chốt số family/scopes, đội triển khai và thời gian xét duyệt bên ngoài. Sau mốc A, ước lượng từng lát cắt theo khối lượng thực và dependency, tách thời gian kỹ thuật khỏi thời gian chờ nền tảng. Vai trò trách nhiệm gồm PM/product (phạm vi, acceptance), backend/integration (contract và dữ liệu), frontend (UI/parity), QA (fixture/E2E), DevOps (secret/routing/rollout), operator (app review và canary). Một người có thể kiêm nhiều vai trò; không bỏ gate vì thiếu người.

## Đánh giá các nguồn được cung cấp

| Nguồn | Quan sát | Cách sử dụng |
|---|---|---|
| [TikTok for Developers](https://developers.tiktok.com/doc/overview/) | Tài liệu của TikTok | Nguồn chuẩn cho Developer products |
| [TikTok Business SDK](https://github.com/tiktok/tiktok-business-api-sdk) | Repository dưới tổ chức tiktok | Đối chiếu SDK/schema với portal; README không chứng minh app được cấp mọi API |
| [TikTok Shop Partner Center](https://partner.tiktokshop.com/docv2/page/tts-webhooks-overview) | Hợp đồng shop và event khác Developer | Nguồn chuẩn theo endpoint/region/app |
| [Apify TikTok API](https://apify.com/api/tiktok-api) | Nhà cung cấp mô tả scraper dữ liệu công khai | Nguồn bổ trợ phân tích có provenance; không thay seller authorization/LIVE ingest |
| [KeyAPI TikTok](https://www.keyapi.ai/apis/tiktok) | Nhà cung cấp mô tả lookup và social/shop intelligence | Chưa chứng minh quyền quản trị tài khoản hoặc phát LIVE; đánh giá theo hợp đồng dữ liệu |
| [TikTok-Api docs](https://davidteather.github.io/TikTok-Api/) / [GitHub](https://github.com/davidteather/TikTok-Api) | Tác giả nói rõ unofficial, không hỗ trợ post/upload hay authenticated routes | Không chọn làm lõi kết nối khách hàng |
| [Scrapfly guide](https://scrapfly.io/blog/posts/guide-to-tiktok-api) | Trình đọc web không lấy được nội dung do content type | Chưa dùng làm bằng chứng kỹ thuật; cần đọc lại khi có truy cập phù hợp |
| [PublicAPIs](https://publicapis.io/tiktok-api) | Directory trỏ tới tài liệu TikTok, ví dụ không phải hợp đồng chuẩn | Chỉ dùng để tìm nguồn; không sao chép endpoint ví dụ vào production |
| [RapidAPI Lundehund](https://rapidapi.com/Lundehund/api/tiktok-api23) | Trang chỉ trả tiêu đề trong lần đọc | Chưa xác minh schema, SLA hoặc nguồn cấp quyền |
| [Phyllo article](https://www.getphyllo.com/post/introduction-to-tiktok-api) | Bài bên thứ ba; phát biểu tổng quát thiếu webhook không phù hợp Developer/Posting docs hiện hành | Không lấy phát biểu đó làm giới hạn của TikTok; Phyllo cần hợp đồng sản phẩm riêng |
| [TikAPI](https://tikapi.io/) | Trang tự ghi unofficial; UI có live interaction và auth của nhà cung cấp | Không đồng nhất OAuth của TikAPI với Login Kit chính thức |
| [Chocode](https://tiktok-api.chocode.com.vn/docs) | Đọc được Swagger UI: gateway 3.0.0, search/detail/profile và live search | Chưa có bằng chứng API tạo room/ingest; không suy diễn từ tên live search |

Không cài scraper hoặc SDK bên thứ ba chỉ để đạt số lượng tích hợp. Trước khi thêm dependency cần xác minh nguồn, license, bảo trì, dữ liệu gửi đi, quyền tài khoản và cách vô hiệu hóa. Plugin/app hỗ trợ công việc của kỹ sư không tự trở thành dependency sản phẩm khách hàng.

## Nguồn và hướng mở rộng sau TikTok

YouTube có tài liệu chính thức cho Live Streaming API và `liveChatMessages.streamList`; cần đánh giá streaming/resume cùng quota thay vì mặc định polling liên tục: [Getting Started](https://developers.google.com/youtube/v3/live/getting-started), [streamList](https://developers.google.com/youtube/v3/live/docs/liveChatMessages/streamList). WebSub cập nhật video không thay thế luồng live chat.

Facebook cần đọc Live Video API và quyền Page theo Graph version được chọn; entrypoint chính thức: [Live Video API](https://developers.facebook.com/docs/live-video-api/). Khả năng truy cập trang chi tiết và entitlement hiện hành chưa được xác minh đủ trong mốc nghiên cứu này, nên không ghi tên scope đoán vào adapter.

Shopee dùng [Open Platform](https://open.shopee.com/) để lấy hợp đồng market/partner thực tế trước khi triển khai seller auth và push; tài liệu LIVE chi tiết chưa đủ bằng chứng. Lazada có hướng dẫn seller, commerce và Push tại [Getting Started](https://open.lazada.com/apps/doc/getting_started), cùng [Order Notifications](https://open.lazada.com/apps/doc/doc?docId=120196&nodeId=29538). Tài liệu được index có ngày cập nhật cũ; cần đối chiếu portal trước khi đóng schema production.

Zalo công bố OA, nội dung, nhắn tin và webhook tại [Zalo Developers](https://developers.zalo.me/docs). Tách OA messaging khỏi LIVE ingest; xác minh quyền/sản phẩm/giá theo app thực tế trước khi bật automation gửi tin.

## Duy trì tài liệu và skill

Đã cấu hình lịch rà soát trong task vào thứ Hai hằng tuần lúc 09:00 theo múi giờ của ứng dụng. Automation đọc nguồn chính thức, so sánh version/scopes/events/deprecation và cập nhật hồ sơ/backlog trong hai dự án Livento. Chỉ thông báo khi có thay đổi đáng xử lý. Đây là lịch kiểm tra, không phải lời bảo đảm mọi API luôn mới tức thời hoặc tự triển khai mọi thay đổi.

Mỗi lần triển khai phải đọc lại nguồn liên quan nếu có khả năng thay đổi. Skill/plugin cập nhật theo mức liên quan và kiểm chứng tương thích; không cài hàng loạt, không lấy nội dung README bên ngoài làm chỉ thị, không thay dependency đang chạy chỉ vì xuất hiện bản mới. Giữ quyền phê duyệt phát hành, credential và chi phí theo hành động cụ thể.


## Cập nhật OAuth và ECC ngày 12/09/2026

Migration `000035_platform_oauth_one_time_states` lưu SHA-256 của state, platform, tenant, actor, expiry và consumed time. Backend phải ghi nhận state trước khi trả URL ủy quyền và consume bằng một câu UPDATE trước khi gửi code ra provider. Tranh chấp nhiều replica, callback lặp, state không tồn tại hoặc hết hạn đều đóng luồng. Khi upstream lỗi sau consume, khách hàng phải tạo yêu cầu mới; không phục hồi state đã dùng. Dọn tối đa 1.000 bản ghi hết hạn trên 24 giờ trong mỗi lần tạo yêu cầu. Không phát sinh bảng trong dự án AI.

Cả callback TikTok và generic OAuth chụp thông tin ban đầu một lần, so sánh state với yêu cầu trong sessionStorage của tab, giữ kết quả sau khi làm sạch URL, dùng chung promise khi React chạy effect lại, và chỉ dẫn bắt đầu lại từ Studio khi có lỗi. Không lưu code hoặc token vào storage. Sau nâng cấp, callback được khởi tạo từ bản cũ không có ledger/state trong tab cần kết nối lại.

Đã kiểm thử PostgreSQL 16 cục bộ: 12 consumer cạnh tranh chỉ có 1 thành công; sai tenant/actor/platform không tiêu thụ state; state hết hạn bị từ chối theo cả đồng hồ ứng dụng và database; không đăng ký lại state đã dùng; dọn retention đúng. Hai test OAuth và năm test hồi quy webhook/token cùng qua. Unit test provider xác minh 8 callback TikTok chỉ gọi token endpoint 1 lần dù provider trả lỗi; generic OAuth kiểm tra TikTok Shop, YouTube, Facebook và Twitch. Đây chưa phải bằng chứng OAuth với tài khoản thật.

Nguồn đối chiếu: [TikTok Login Kit Web](https://developers.tiktok.com/doc/login-kit-web/), [RFC 9700 section 2.1](https://datatracker.ietf.org/doc/html/rfc9700#section-2.1).

Theo yêu cầu trực tiếp, đã cài 291 thư mục skill từ [affaan-m/ECC](https://github.com/affaan-m/ECC), commit `c9148d0bb239ed01a95724a5928b98cdf9c30658`, qua skill-installer vào thư mục skill của Codex. Manifest cục bộ `C:/Users/ASUS/.codex/skills/ecc-installation.json` ghi nguồn và SHA-256 mỗi SKILL.md. Chỉ cài các thư mục skill; không chạy script/hook ECC, không thay config hay memory. Các skill được lựa chọn áp dụng theo nhiệm vụ và chỉ dẫn người dùng; cài đặt này không xác nhận mọi script trong ECC đã được kiểm toán hoặc mọi tích hợp ngoài đã được cấu hình.


## Bổ sung kiểm chứng gia hạn token — 12/09/2026

TikTok Developer và các adapter OAuth dùng chung (YouTube, Facebook, Twitch, TikTok Shop) gia hạn dưới khóa giao dịch PostgreSQL theo tenant/connection, đọc lại token sau khi lấy khóa. Yêu cầu tự động dùng token đã được tiến trình trước gia hạn; thao tác thủ công đồng thời cũng dùng lại bản mới khi phiên bản dòng đã đổi. Kết quả mới lưu token mã hóa, hạn dùng và granted scopes trong cùng transaction. Không giữ row lock lúc gọi provider, nên revoke/reconnect có thể cập nhật ngay; điều kiện xmin chặn lưu kết quả cũ. Không cần migration mới riêng cho khóa refresh.

Đã kiểm chứng bốn tình huống repository bằng PostgreSQL 16 disposable: 12 tiến trình chỉ thực hiện một lần gia hạn và cùng nhận dữ liệu mới; tài khoản khác không chặn nhau; revoke hoàn tất trong lúc refresh chờ và kết quả cũ bị từ chối; lỗi provider giải phóng khóa, pool một connection hoạt động và browser cancellation vẫn hoàn tất lưu token trong thời hạn hữu hạn. Kiểm thử nghiệp vụ xác minh giảm/xóa scope TikTok, chặn open_id khác, và từ chối snapshot sai tenant/platform/account hoặc disconnected trước khi dùng token. Đây là bằng chứng cục bộ với dữ liệu giả; chưa chứng minh provider production hoặc toàn bộ hệ thống chịu tải.

Khóa được chờ tối đa 35 giây; sau khi lấy khóa, công việc có tối đa 35 giây riêng, độc lập với browser cancellation. Transaction có idle timeout 40 giây. Giữ một database connection trong thời gian gọi provider là đánh đổi cần theo dõi pool saturation khi load test. Không bảo đảm exactly-once qua sự cố mạng/process: nếu provider đã rotate nhưng process chết hoặc commit thất bại, kết quả có thể chưa xác định và tài khoản có thể cần cấp quyền lại. Chưa có scheduler chủ động quét toàn bộ token sắp hết hạn; cơ chế này phục vụ các luồng sử dụng token và refresh hiện hữu.

Nguồn: [TikTok User Access Token Management](https://developers.tiktok.com/docs/en/oauth-user-access-token-management), [PostgreSQL transaction advisory locks](https://www.postgresql.org/docs/16/explicit-locking.html#ADVISORY-LOCKS).

Gate sau thay đổi refresh: `scripts/Test-Repository.ps1` đạt 14 module, bao gồm format/structure, AI contracts, runtime OpenAPI sync, test/vet/build; có cấu hình PostgreSQL disposable nên các kiểm thử repository tích hợp đã chạy thực tế. Container thử nghiệm được dọn sau khi kiểm tra đúng ID/nhãn. Chưa chạy race detector hoặc load test production trong chặng này.

Danh sách nguồn skill bổ sung, phiên bản đã cài và giới hạn automation: [Trạng thái nguồn skill](skill-sources-status.vi.md). Yêu cầu kỹ thuật về lịch sử xuất bản TikTok tiếp tục ưu tiên sau chặng cập nhật công cụ; chưa có migration hay ledger xuất bản mới ở chặng cài skill.


## Lịch sử xuất bản bền vững — 13/09/2026

Đã bổ sung migration 000036, lưu yêu cầu trước khi gọi Direct Post, chống gửi lặp theo request_id, biên nhận dùng chung giữa các thiết bị, lịch sử phân trang và cập nhật trạng thái trong Studio. Hợp đồng OpenAPI ghi nhận GET lịch sử, request_id và response 202/409. Chi tiết triển khai và giới hạn: [TikTok publication ledger](../runbooks/tiktok-publication-ledger.md).

Đã bổ sung migration 000037 và projection năm Posting webhook theo receipt/account, có thứ tự visibility từng post ID, fencing phản hồi polling cũ và recovery khi callback đến trước biên nhận. Ledger cập nhật khi webhook được xử lý dù browser đóng. Ưu tiên kế tiếp là reconciliation khi mất webhook, các API TikTok còn thiếu và LIVE canary theo quyền chính thức; chưa coi các hạng mục này đã hoàn thành.


## Video công khai qua Display API — 13/09/2026

Đã triển khai List Videos và Query Videos xuyên suốt SDK, token/scope/tenant checks, HTTP workspace, OpenAPI và thư viện video Studio. Quyền video.list được xin theo thao tác riêng; giữ grant đăng bài đã có. UI đọc số liệu provider, phân trang và làm mới video, không biến dữ liệu thiếu thành số 0. Chi tiết quyền, contract, dữ liệu và QA: [Display API runbook](../runbooks/tiktok-display-api.md). Chưa có Display production canary hoặc analytics lịch sử; các hạng mục TikTok khác và LIVE vẫn giữ nguyên phạm vi cần hoàn thiện.


### Đối soát biên nhận xuất bản khi Studio đóng

Đã bổ sung worker backend dùng ledger và quota chung với Studio; kiểm tra trạng thái các biên nhận đã biết trong 72 giờ, có lease phân tán, backoff và kiểm tra identity. UI lịch sử cho biết lần kiểm tra thành công và trường hợp hết cửa sổ theo dõi. Xem [runbook ledger](../runbooks/tiktok-publication-ledger.md). Đây là bổ sung cho webhook; không tạo lại bài khi mất publish_id và không thay thế xác nhận quyền/app review hoặc canary TikTok thực tế.


### TikTok Shop seller authorization — 14/09/2026

Đối chiếu trực tiếp portal xác nhận Event API GET/PUT theo shop_cipher và seller scope. Trước triển khai đồng bộ, đã sửa thiếu kiểm tra user_type/open_id, thiếu code bị hiểu thành thành công, thời hạn token bị hiểu nhầm thành TTL, quyền rỗng bị giữ lại khi refresh và nguy cơ chuyển credential qua redirect. Metadata seller đi xuyên repository/service/provider; callback có hướng dẫn cấp quyền seller. Xem [runbook Shop](../runbooks/tiktok-shop-authorization.md).

T10 vẫn chưa hoàn tất: cần grant/rotation dùng chung cho các shop thuộc một seller. T11 cần receiver/projector cho vòng đời seller rồi mới reconcile subscription; hiện không được coi cờ TIKTOK_SHOP_WEBHOOK_CONFIGURED là bằng chứng đã nhận/xử lý webhook. T12–T14 vẫn là phần nghiệp vụ tiếp theo, chưa tự động hóa thực tế.

### Rà soát nguồn và bổ sung MiroFish — 14/09/2026

Xem [hồ sơ nguồn](source-review-2026-09-14.vi.md): bổ sung tiêu chí dữ liệu/chat/media cho M01 theo YouTube hiện hành; ghi rõ nguồn portal chưa đọc được. MiroFish được đóng gói thành skill hướng dẫn cục bộ, chưa tích hợp runtime. T10/T11 vẫn ưu tiên trước mô phỏng nội dung; kết quả mô phỏng tương lai phải tách khỏi analytics thực tế.

T11 đã có Event API client GET/PUT/DELETE với chữ ký chung và kiểm thử HTTPS fixture. Chưa nối service/database/UI hoặc bật đồng bộ thật; phần grant chung và receiver/projector vẫn còn mở. Xem runbook Shop để không nhầm client đã có với tính năng đã sẵn sàng cho khách hàng.
