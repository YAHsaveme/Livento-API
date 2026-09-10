# LIVENTO commercial plans and entitlements

Ngày cập nhật: 2026-07-26

Tài liệu này mô tả nguồn sự thật duy nhất cho bảng giá LIVENTO, cách quyền lợi
được snapshot khi thanh toán và cách các service kiểm tra hạn mức. Giá và quyền
lợi công khai không được hard-code lại ở Frontend.

## Nguồn sự thật

- Migration catalog: `migrations/000024_commercial_plans_entitlements.up.sql`.
- API công khai: `GET /api/v1/customer/plans/catalog`.
- API gói đang áp dụng: `GET /api/v1/workspaces/{tenantID}/billing/entitlements`.
- API nội bộ dùng hạn mức:
  `POST /internal/v1/entitlements/consume`.
- OpenAPI: `docs/openapi/customer.openapi.yaml`.

Frontend chỉ render dữ liệu từ catalog. Backend tự tính số tiền giảm, phần trăm
giảm và thời hạn gói. Checkout chỉ dùng `amount_vnd` do Backend trả về; giá gốc
không được dùng làm số tiền thu.

## Giá đã phê duyệt

| Gói | Giá gốc | Giá bán | Quy đổi |
| --- | ---: | ---: | ---: |
| Free | 0đ | 0đ | Dùng thử |
| Day | 49.000đ | 49.000đ | 24 giờ |
| Month | 1.470.000đ | 999.000đ | 1 tháng |
| Quarter | 4.410.000đ | 2.700.000đ | 900.000đ/tháng |
| Year | 17.640.000đ | 9.990.000đ | 832.500đ/tháng |

Gói Year tiết kiệm 7.650.000đ so với giá gốc và thấp hơn 810.000đ so với mua
bốn gói Quarter. Các con số này được tính và trả từ Backend.

## Nhóm quyền lợi

Catalog hiện có 43 entitlement thuộc các nhóm:

- AI KOL và giọng nói;
- sản phẩm, kịch bản và luồng phê duyệt;
- thành viên và vai trò chi tiết;
- phiên livestream, thời lượng phòng, phút AI KOL và phản hồi giọng nói;
- kết nối nền tảng, phát đồng thời và RTMP;
- bình luận realtime, purchase intent, cảm xúc và operator interrupt;
- moderation, luật theo ngành và cảnh báo Critical;
- độ phân giải, watermark và branding;
- recording, storage và data retention;
- analytics, CSV, API, signed webhook và báo cáo định kỳ;
- Budget Guard, onboarding, SLA hỗ trợ và early access.

Mỗi entitlement có một `enforcement_mode`:

| Mode | Cách áp dụng |
| --- | --- |
| `quota` | Gọi API consume nguyên tử trước thao tác làm tăng usage. |
| `configuration` | Ẩn/khóa UI và Backend từ chối cấu hình không thuộc gói. |
| `provider` | Ngoài entitlement còn cần credential và quyền từ nền tảng. |
| `catalog` | Cam kết thương mại/vận hành, không phải quota kỹ thuật. |

## Snapshot và tính nhất quán thanh toán

Khi thanh toán thành công, `customer_subscriptions` lưu:

- mã và version của plan;
- snapshot đầy đủ của plan;
- snapshot entitlement trong chu kỳ;
- thời điểm bắt đầu và kết thúc chu kỳ.

Việc cập nhật bảng giá sau này không làm thay đổi quyền lợi khách hàng đã mua
trong chu kỳ hiện tại. Subscription Free được resolve an toàn khi tenant chưa
có giao dịch trả phí.

## Quota atomic và idempotency

Service gọi `POST /internal/v1/entitlements/consume` với:

- `tenant_id`;
- `entitlement_key`;
- `quantity`;
- `event_key` duy nhất, nên gắn với loại tài nguyên và ID của thao tác.

`CUSTOMER_INTERNAL_SECRET` phải là secret ngẫu nhiên backend-only và được so
sánh constant-time. Giao dịch database khóa counter, kiểm tra limit, tăng usage
và ghi event idempotent trong cùng transaction. Retry cùng idempotency key
không bị trừ quota lần hai.

## Vai trò workspace

- `owner`: toàn quyền, billing và quản trị workspace;
- `admin`: quản trị vận hành, trừ quyền owner-only;
- `content`: AI KOL, sản phẩm, kịch bản và tài sản;
- `operator`: phiên live, AI runtime và broadcast;
- `moderator`: hàng đợi kiểm duyệt và quy tắc moderation;
- `viewer`: chỉ đọc;
- `member`: vai trò tương thích ngược với dữ liệu cũ.

API vẫn kiểm tra tenant scope và permission ở Backend; UI không phải ranh giới
bảo mật.

## Phụ thuộc nhà cung cấp

Entitlement không tự cấp quyền cho tài khoản mạng xã hội. TikTok, Facebook,
YouTube và các nền tảng khác chỉ được bật khi:

1. ứng dụng đã qua App Review tương ứng;
2. tài khoản khách hàng có quyền LIVE;
3. OAuth/RTMP credential hợp lệ được lưu mã hóa;
4. RTMP host nằm trong allowlist production;
5. buổi rehearsal private/unlisted đã vượt qua kiểm định.

Tương tự, checkout production cần MoMo credential và callback HTTPS thật. Không
đưa provider secret vào Vercel hoặc mã nguồn Frontend.

## Quy trình phát hành

1. Tạo snapshot/branch database.
2. Chạy migration đến version `24`.
3. Tạo `CUSTOMER_INTERNAL_SECRET` trong secret manager.
4. Deploy customer-service và API gateway trước Frontend.
5. Smoke test catalog, checkout, entitlement snapshot và quota idempotency.
6. Deploy Frontend với `VITE_LIVENTO_API_BASE_URL` trỏ tới HTTPS API thật.
7. Kiểm tra bảng giá desktop/mobile và một checkout sandbox end-to-end.
