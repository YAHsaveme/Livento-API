# Rà soát nguồn Facebook và upstream — 21/09/2026

Phạm vi Facebook theo yêu cầu hiện tại; đây là baseline nghiên cứu mới, không phải bằng chứng tính năng mới đã chạy production. So với [14/09](source-review-2026-09-14.vi.md), lần này đã đọc được tài liệu Meta bằng trình duyệt sau khi công cụ web trả 429/Internal Error. Không sử dụng bản sao trên domain bên thứ ba làm căn cứ hợp đồng.

## Deadline và thay đổi ảnh hưởng Livento

| Mốc | Bằng chứng chính chủ, kiểm tra 21/09 | Tác động / backlog |
|---|---|---|
| 24/09/2026 | [Bảng phiên bản](https://developers.facebook.com/docs/graph-api/changelog/versions/) và [v26](https://developers.facebook.com/docs/graph-api/changelog/version26.0): Graph v20.0 bị gỡ | FB-00 P0: xác nhận version đang triển khai trước hạn. Source dùng env, `.env.example` để trống; chưa biết production có bị ảnh hưởng trực tiếp |
| 29/07/2026 → 27/10/2026 | [v26](https://developers.facebook.com/docs/graph-api/changelog/version26.0): Commerce Order Management bị chặn ở v26+, gỡ ở mọi version còn lại ngày 27/10; không có API thay thế | FB-10: loại phương án nhập đơn dựa trên `commerce_orders`; Page live và quản lý đơn Livento là hai hợp đồng khác nhau |
| 27/10/2026 | [v26](https://developers.facebook.com/docs/graph-api/changelog/version26.0): loại protocol cũ trên version còn lại | FB-00: audit `date_format`, root `?ids=`, legacy ETag/304 và các query option bị bỏ; không tự downgrade để tránh deadline |
| Chưa chốt ngày toàn version | [v26](https://developers.facebook.com/docs/graph-api/changelog/version26.0): một số trường Page NPE cũ bị bỏ | FB-01: chỉ request field cần thiết. Không đổi câu “khoảng 90 ngày” thành deadline chính thức |
| Có hiệu lực khi v26 ra mắt | [v25](https://developers.facebook.com/docs/graph-api/changelog/version25.0): nhiều Page/Post/Video/Story Insights metrics bị bỏ trên mọi version | FB-09: phân biệt reach cũ và media views mới; dùng metric registry, không nối biểu đồ như cùng định nghĩa |
| 21/01/2027 | [Bảng phiên bản](https://developers.facebook.com/docs/graph-api/changelog/versions/): Graph v21.0 hết hạn | Theo dõi sau FB-00; không nhầm vòng đời Graph với Marketing API |

Phiên bản Graph đã đọc: v26.0 phát hành 29/07/2026, hạn TBD; v25.0 đến 29/07/2028; v24.0 đến 18/02/2028; v23.0 đến 08/10/2027; v22.0 đến 20/05/2027. Bảng Marketing có lịch riêng. Đây là snapshot ngày kiểm tra, không tự cập nhật cấu hình hệ thống.

## Danh mục nguồn và mức bằng chứng

Tất cả nguồn dưới đây kiểm tra ngày **21/09/2026**. “Đọc” là nội dung tài liệu, không phải entitlement tài khoản hay API call production.

| ID | Nguồn | Kết quả và quyết định |
|---|---|---|
| META-01 | [Docs](https://developers.facebook.com/docs/), [Graph](https://developers.facebook.com/docs/graph-api/), [Developer home](https://developers.facebook.com/) | Web reader lỗi hoặc chuyển login; các trang hợp đồng cụ thể đọc được bằng browser |
| META-02 | [Versions](https://developers.facebook.com/docs/graph-api/changelog/versions/) | Đọc trực tiếp; lưu deadline ở bảng trên |
| META-03 | [v26 changelog](https://developers.facebook.com/docs/graph-api/changelog/version26.0) | Đọc; phân biệt Graph/Marketing và thay đổi có hiệu lực mọi version |
| META-04 | [v25 changelog](https://developers.facebook.com/docs/graph-api/changelog/version25.0) | Đọc; metric thay thế gồm `page_total_media_view_unique`, `page_media_view`, `post_total_media_view_unique`, `post_media_view`. `metadata=1` cũng đã ngừng; không dùng để khám phá schema runtime |
| META-05 | [Out-of-cycle](https://developers.facebook.com/docs/graph-api/changelog/out-of-cycle-changes) | Index đọc được, mục mới nhất hiển thị 2025. Điều này không chứng minh mọi sản phẩm Meta không đổi trong 2026 |
| META-06 | [Live overview](https://developers.facebook.com/docs/live-video-api/) | Đọc; Page permissions, App Review, tuổi tài khoản/followers; entitlement Livento chưa xác minh |
| META-07 | [Broadcast](https://developers.facebook.com/documentation/live-video-api/guides/streaming) | Đọc create/status/end; stream health không query nhanh hơn 2 giây. Không sao chép ví dụ chứa token query vào log/UI |
| META-08 | [Interact with viewers](https://developers.facebook.com/documentation/live-video-api/interact-with-viewers) | Đọc polling comments/reactions và SSE trên streaming-graph. SSE không phải Page webhook; chưa có trong connector |
| META-09 | [Live changelog](https://developers.facebook.com/documentation/live-video-api/changelog) | Đọc; RTMPS bắt buộc, scheduling cũ đã bỏ. Trang chỉ hiển thị sáu mục, mới nhất 2021; không dùng tuổi changelog để kết luận API bất biến |
| META-10 | [Webhook getting started](https://developers.facebook.com/docs/graph-api/webhooks/getting-started) | Đọc challenge/HMAC, batching, retry 36 giờ. mTLS được mô tả theo sản phẩm; không tự bật cho Page chỉ vì có phần WhatsApp |
| META-11 | [Page webhooks](https://developers.facebook.com/docs/graph-api/webhooks/getting-started/webhooks-for-pages) | Đọc `feed`, `messages`, Page tasks, `subscribed_apps`. Backend mới nhận receipt, chưa tương đương dữ liệu comment đã vào AI |
| META-12 | [Rate limits](https://developers.facebook.com/docs/graph-api/overview/rate-limiting) | Đọc quota theo token/use case và usage headers; không áp dụng một quota cố định cho mọi khách hàng |
| META-13 | [App Review](https://developers.facebook.com/docs/app-review/) | Đọc; người dùng ngoài app/business roles cần quyền được duyệt. Business verification là quy trình riêng có thể áp dụng; chưa xác minh dashboard của Livento |
| META-14 | [Pages get started](https://developers.facebook.com/docs/pages-api/getting-started/) | Đọc accounts/tasks/feed. Có tên permission bất nhất với Live docs; FB-01 phải giải quyết trước đổi scope |
| META-15 | [v19 Groups removal](https://developers.facebook.com/docs/graph-api/changelog/version19.0) | Đọc; Groups API/quyền và cài app vào group bị gỡ 22/04/2024. Không cam kết Group automation từ Live overview cũ |
| META-16 | [Login beta 27/08](https://developers.facebook.com/blog/post/2026/08/27/new-from-facebook-login-beta/) | Đọc: Web FedCM là opt-in qua JS SDK; không tự thêm SDK hoặc đổi OAuth Page hiện hữu. Nội dung cuối bài ghi 24/08 khác tiêu đề/đầu bài 27/08; ghi bất nhất, không coi là deadline bắt buộc |
| META-17 | [Meta News](https://developers.meta.com/resources/blog/) | Đọc announcement v26/Login; dùng khám phá, không thay endpoint reference |
| META-18 | [Meta Postman](https://www.postman.com/meta/facebook/overview?sideView=agentMode) và [overview chuẩn](https://www.postman.com/meta/facebook/overview) | Overview xác nhận workspace chính thức; collection detail timeout. Chưa coi collection đã được kiểm chứng schema, không chạy request/import agent |
| META-19 | [GitHub facebook-api topic](https://github.com/topics/facebook-api) | Đã đọc để khám phá; repository cộng đồng không phải nguồn quyền/endpoint Meta |
| META-20 | [Permissions Reference](https://developers.facebook.com/documentation/development/permissions) | Đọc bằng browser, cập nhật 14/09. Canonical `pages_read_engagement`, không có tên `pages_manage_read_engagement` trong bảng; `pages_read_user_content` dành cho UGC gồm comments. Ghi dependencies scopes, Advanced Access cần Business Verification và regrant khi permission không dùng 90 ngày vào FB-01/02/11 |

Chưa xác minh: market/account restrictions cụ thể tại Việt Nam, Page tasks/grants thực, App Review/business verification của Livento, quota đang cấp, webhook subscription của App, token expiry/revoke thật, AI/media canary. Không đưa thông tin credential vào báo cáo. Kết quả dò source chọn lọc không thấy `commerce_orders`, `date_format`, `overlay_url` trong connector/phạm vi kiểm tra; không mở rộng kết luận thành audit toàn hạ tầng.

## Upstream AI

Checkout AI vẫn ở `eead8f2e211b77c4c40e925c7c8e6d7284634684`, working tree sạch lúc đọc. `verify-ai-contracts.py --ai-root ../ai-livestream-commerce-vn` PASS: 4 schema, 60 operation, refs và embedded catalog khớp. `sync-runtime-operations-contract.py --check` PASS. Không import/chạy/sửa AI code; không đổi compatibility manifest để tạo cảm giác có cập nhật.

## Các nguồn skill theo yêu cầu ban đầu

Bằng chứng máy đọc: [skill-sources.json](source-reviews/2026-09-21/skill-sources.json). Script so sánh đầy đủ tree blob theo commit; cây bị truncate hoặc lỗi HTTP được đánh dấu `unverified`, không ghi `unchanged`. SHA-256 của **292 + 20 + 169 = 481 file** trong ba manifest cục bộ đều khớp trước cập nhật mới. Đây không phải audit nội dung mọi skill/runtime.

| Nguồn | Commit ngày kiểm tra | So với baseline / tương thích |
|---|---|---|
| [ECC](https://github.com/affaan-m/ECC/compare/8321021c54d670126ce3b2969d5deb880b4b0c2a...2b6e839771e53096d8451a213d40dc64ec8acac0) | `2b6e839771e53096d8451a213d40dc64ec8acac0` | 188 file thay đổi; ba canonical SKILL.md thay đổi: cost-tracking, gateguard, security-review. 292 canonical skills vẫn giữ nguyên số lượng |
| [open-kritt](https://github.com/Kritt-ai/open-kritt/compare/980f58af2c7f3da4acb359482f5c9f79523f28ee...43e1d19a00ce50bd93253d1c6c3a48cfffbcc4c3) | `43e1d19a00ce50bd93253d1c6c3a48cfffbcc4c3` | 11 commit/96 file; 0 SKILL.md trong tree đầy đủ. Ứng dụng có DeepSeek execution, provider Active controls, Fast mode opt-in, thay image Docker/Python; không cài như skill |
| [midudev/autoskills](https://github.com/midudev/autoskills/tree/0ec725320d2137253ab2e68e7ba8a072148e741a) | `0ec725320d2137253ab2e68e7ba8a072148e741a` | Không đổi; npm `0.3.6`, Node `>=22.6.0`; không chạy CLI. Website [autoskills.sh](https://www.autoskills.sh/) đọc được; nhãn review không thay kiểm tra từng bundle |
| [Toolsai](https://github.com/Toolsai/auto-skill/tree/f4e042cb17185722383164863f86fcb277e79f93) | `f4e042cb17185722383164863f86fcb277e79f93` | Không đổi; skill tĩnh đã có, không nạp kinh nghiệm mẫu hoặc kích hoạt tự học |
| [MaTriXy](https://github.com/MaTriXy/auto-skill/tree/71d13154782ff4023e885e5c75c27e0a77036090) | `71d13154782ff4023e885e5c75c27e0a77036090` | Không đổi; ba skill khác CLI/MCP/hooks, không bật runtime |
| [ECNU-ICALK](https://github.com/ECNU-ICALK/AutoSkill/tree/94c47ca488d4ba4117d20272e66d49b9877e68cf) | `94c47ca488d4ba4117d20272e66d49b9877e68cf` | Không đổi; chỉ một canonical skill, tổng 5.593 SKILL.md gồm kho dữ liệu. Không nhập corpus |
| [MiroFish](https://github.com/666ghj/MiroFish/tree/39d849138ef254f6c737ab4c4705e5545dbe31d4) | `39d849138ef254f6c737ab4c4705e5545dbe31d4` | Không đổi; tree đầy đủ 156 entries/128 blobs, **0 SKILL.md**. Skill cục bộ là wrapper do Codex viết |

Diff ECC đã đọc: `cost-tracking` mô tả cache cost snapshot mới, không thay nguồn báo cáo `costs.jsonl`; `gateguard` giải thích partial apply khi batch; `security-review` đổi ví dụ placeholder để tránh harness thay thế đối số. Khi áp dụng vào Go/PostgreSQL vẫn phải dùng placeholder theo driver, không chép dấu `?` cho PostgreSQL. Những thay đổi hook, installer, telemetry và Codex config trong cùng repo không thuộc cập nhật skill tĩnh.

MiroFish được đọc lại `backend/pyproject.toml`, `backend/app/config.py`, blueprints, `.env.example`, `frontend/package.json`: Python `>=3.11,<3.13`; `zep-cloud==3.25.0`, `camel-oasis==0.2.5`, `camel-ai==0.2.78`; Flask, Vue/Vite 7. Config yêu cầu LLM/Zep Cloud và từ chối `ZEP_API_URL`. Default LLM dùng OpenAI, env example dùng DashScope; không mặc định cho rằng hai luồng có cùng data residency/chi phí. Python 3.14 cục bộ không thỏa runtime manifest. Không chạy ứng dụng hoặc gửi dữ liệu tới LLM/Zep.

Đề xuất wrapper `mirofish`: bỏ câu bắt buộc ưu tiên TikTok đã lỗi thời, lấy ưu tiên từ task hiện hành; bổ sung cấm sửa product-spec; ghi ngày kiểm tra mới và các bất biến dữ liệu mô phỏng. Không có runtime contract diff nên không đề xuất nâng MiroFish chỉ vì đến kỳ. Mọi mô phỏng phải có source/run/scenario/model, tenant và nhãn giả định; không nhập analytics khách hàng, không cấp quyền Facebook thật.

Các repository bổ sung và kết quả cài skill theo yêu cầu tiếp theo được ghi trong [hồ sơ skill riêng](skill-source-review-2026-09-21.vi.md) để không làm sai baseline kiểm tra trên. Sau cập nhật, 542 hash file khớp; đã cài 5 skill và cập nhật 3 entrypoint ECC.

## Kiểm chứng cục bộ của đợt rà soát

- AI contract checker: 4 schema, 60 operation, reference/embed khớp; runtime operations contract không drift.
- Studio API tests: 22/22 PASS.
- Go: toàn bộ test `internal/facebookapi` và `internal/provideroauth` PASS; các test tên Facebook/IntegrationCatalog/IntegrationReadiness/PlatformOAuth trong usecase/http PASS; Facebook webhook package PASS.
- Công cụ rà soát/capacity có test offline cho local drift, missing file, path escape, tree truncate, network failure, complete diff và công thức. Kết quả cuối xem [biên bản kiểm chứng](source-reviews/2026-09-21/validation.md).

Đây là kiểm chứng cục bộ; không chạy migration, load test hoặc livestream/provider canary thật. Hợp đồng notification và các mục NT là [kế hoạch riêng](notification-platform-plan.vi.md), chưa triển khai platform.
