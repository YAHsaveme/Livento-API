# Rate card chi phí mỗi phiên (M7.3)

File: [`config/cost-rates/2026-10-22.lemonslice-overage.json`](../../config/cost-rates/2026-10-22.lemonslice-overage.json).
Version: `2026-10-22.1-lemonslice-overage`. Chỉ là cấu hình tùy chọn, không tự kích hoạt.

## Cơ chế hiện có

- **platform-admin-service** đọc JSON từ `LIVENTO_COST_RATES_FILE` khi khởi động (`loadConfig` → `loadRateCard` trong `main.go` / `session_costs.go`). Không đặt ở usage-service, ai-connector hoặc Runtime; không có bảng DB rate card.
- Schema strict: `version`, `llm[]` (provider/model/input_per_1m_usd/output_per_1m_usd), `tts[]` (provider và đúng một giá per_1k_chars_usd hoặc per_audio_second_usd), `avatar[]` (provider/per_minute_usd). Không hỗ trợ metadata, gói tháng, bậc giá, GPU-hour hay LiveKit. Nguồn và ngày nằm ở tài liệu này để không đổi schema.
- Tra đúng provider/model; Runtime phát LLM provider=`openai_compatible`, model giữ nguyên cấu hình, avatar provider=`lemonslice`. Không thêm alias hay áp giá Qwen cho Gemini.
- Tiền chỉ tính khi đọc `GET /api/v1/platform-admin/costs/sessions` từ `session_cost_events`/view `platform_admin_session_costs_v1`; không ghi giá vào event. Đổi card và khởi động lại sẽ tính lại cả lịch sử, response có `rates_version`. Ngày trong tên/version không tạo hiệu lực theo thời gian cho từng event.
- Bỏ biến/file cấu hình: tất cả giá unknown như trước. File không đọc được hoặc JSON sai làm validation startup thất bại khi platform admin bật. Không điền giá thiếu bằng 0/null hoặc một entry thiếu trường giá; bỏ cả entry để giữ unknown.
- USD, không FX. Các biến FX/cost-input của dashboard khác không áp dụng cho route này. Không tính margin.

## Nguồn và cơ sở giá

Nguồn tất cả số bên dưới: **Anh cung cấp trong yêu cầu RATE CARD ngày 2026-10-22**, không phải bảng giá mới được xác minh từ vendor. Tài liệu lịch sử `D:/LiventoWorkspace/023-prep/PRICING_DECISION_2026-10-18.md` có cùng các giá LemonSlice/Qwen/GPU; không lấy các giả định tỷ giá, VAT hoặc lợi nhuận trong tài liệu đó vào card.

Ngày ghi nhận/cơ sở cấu hình: **2026-10-22**. Ngày hiệu lực hợp đồng vendor chưa được xác nhận; card chỉ có tác dụng sau lần operator cấu hình và restart được duyệt. Chưa kích hoạt trên server trong PR này.

| Vendor / metric | Đơn vị và giá USD | Áp dụng trong file / giới hạn |
|---|---|---|
| LemonSlice Professional | $100/tháng, gồm 610 phút; vượt $0.19/phút | Chỉ đưa **$0.19/phút vượt gói** vào avatar. |
| LemonSlice Scale (Anh ghi “tháng 3”) | $240/tháng, gồm 1463 phút; vượt $0.19/phút | Cùng giá vượt gói; không tự chuyển plan/tháng. Lịch chuyển gói cần xác nhận. |
| LLM qwen3.7-flash input | $0.03 / 1 triệu input token | `openai_compatible` + đúng `qwen3.7-flash`. |
| LLM qwen3.7-flash output | $0.13 / 1 triệu output token | Phải có đủ cả hai lượng token được provider báo. |
| LLM gemini-3.8-flash (S2 theo bàn giao) | Chưa có giá | Bỏ entry; LLM unknown, không dùng giá Qwen. Model có prefix/alias khác cũng unknown. |
| Vast.ai / VieNeu TTS GPU rental | ≈ $0.092 / giờ thuê máy | **Ước tính, cần cập nhật** khi thuê lại; máy cũ đã xóa. Ghi nhận ở đây, `tts: []`. Giờ thuê gồm idle/shared GPU, không phải giây audio hay thời gian synth. Schema không có GPU allocation; không quy đổi rồi nhân giây audio. |
| LiveKit Cloud Build | Free; 60 phút egress/transcode mỗi tháng | Không phải participant minute. Không suy ra giá phút bằng 0. |
| LiveKit Cloud Ship | $50/tháng; giá phút egress chưa biết | Bỏ giá; schema và nguồn measured egress chưa có nên LiveKit USD luôn unknown. |
| Biên lợi nhuận | Không tính | Giữ unknown. |

**LemonSlice trong card là kịch bản ước tính theo giá vượt gói cho mọi phút avatar đo được**, không phải phân bổ hóa đơn Professional/Scale. Không cộng phí gói tháng và không giả định phút thuộc allowance bằng 0. Cơ chế hiện tại không biết quota dùng chung theo tháng hay phần nào của phiên nằm trong gói; $100/610 hoặc $240/1463 cũng không phải giá vượt gói. Main Management cần duyệt cơ sở này trước kích hoạt; nếu cần phân bổ đúng hóa đơn thì card hiện tại chưa hỗ trợ.

TTS vẫn unknown dù có số ký tự/audio. Khi Gemini đang chạy, chỉ phần avatar LemonSlice có thể hiện tiền (nếu có evidence); static avatar không được suy thành LemonSlice. Tổng phiên/summary là `partial`, `value=null`, phần biết nằm riêng ở `known_usd`. Không có evidence nào thì vẫn unknown, không tạo tiền bằng cấu hình. Chi phí/phút tổng vẫn unknown khi tổng chưa đầy đủ.

## Bật trên server — chỉ Main Management sau review/gate/deploy

1. Giữ nguyên các cờ hiện hữu. PR không đổi compose, env, image hoặc production. `LIVENTO_COST_EVENTS_ENABLED` là ingest ở ai-connector; `USAGE_EVIDENCE_COST_ENABLED` là producer Runtime, mặc định đều OFF trong code. Bàn giao ghi đã ON trên server; phải giữ nguyên trạng thái được duyệt, không bật lại trong công việc rate card.
2. Trong gói deploy được duyệt, copy đúng JSON đến `/opt/livento/config/cost-rates/2026-10-22.lemonslice-overage.json`, kiểm checksum với file đã review. File không được Dockerfile đóng vào image. **Trước khi recreate**, kiểm quyền và cú pháp/schema trên đúng file:

   ```sh
   RATE_FILE=/opt/livento/config/cost-rates/2026-10-22.lemonslice-overage.json
   chmod 0444 "$RATE_FILE"
   stat -c '%a %u:%g %n' "$RATE_FILE"
   stat -c '%a %u:%g %n' / /opt /opt/livento /opt/livento/config /opt/livento/config/cost-rates
   ```

   File phải đọc được bởi UID 65532; **mọi thư mục cha phải có quyền `x` cho UID 65532** để đi qua đường dẫn. Nếu chưa đạt thì dừng, sửa quyền đúng phạm vi rồi kiểm lại; không recreate để thử. Từ checkout đã review, chạy test load chính JSON giao và so byte với file đích (không chỉ kiểm một JSON mẫu khác):

   ```sh
   (cd cmd/platform-admin-service && GOWORK=off go test . -run '^TestVendorRateCard20261022$' -count=1) &&
     cmp config/cost-rates/2026-10-22.lemonslice-overage.json "$RATE_FILE"
   ```

   Chỉ tiếp tục khi cả test strict JSON/schema và `cmp` đều thành công; nếu host không có Go/cache thì thực hiện test ở môi trường kiểm duyệt và xác minh checksum file đích khớp chính file đã test trước khi recreate.
3. Bổ sung vào **override đang dùng của S1: `/opt/livento/deploy/s1/docker-compose.023.yaml`** của `platform-admin-service` (ghép với env/volumes hiện có):

   ```yaml
   services:
     platform-admin-service:
       environment:
         LIVENTO_COST_RATES_FILE: /app/config/cost-rates/2026-10-22.lemonslice-overage.json
       volumes:
         - /opt/livento/config/cost-rates/2026-10-22.lemonslice-overage.json:/app/config/cost-rates/2026-10-22.lemonslice-overage.json:ro
   ```

   Chỉ thêm biến vào host `.env` không tự truyền vào container. Không đặt đường dẫn container thành đường dẫn host. Lưu bản cấu hình trước thay đổi.
4. **Trước khi recreate**, kiểm rendered compose bằng đúng bộ compose/override của S1:

   ```sh
   docker compose -p livento --env-file /opt/livento/deploy/.env.023 \
     -f /opt/livento/api/docker-compose.yaml \
     -f /opt/livento/deploy/s1/docker-compose.023.yaml --profile app config | grep COST_RATES
   ```

   Xác nhận `LIVENTO_COST_RATES_FILE` trỏ đúng đường dẫn container ở bước 3, đồng thời kiểm mount read-only trong rendered config. Chỉ sau khi mọi preflight thành công mới recreate **platform-admin-service** bằng cùng bộ compose/override và kiểm health/startup ngay trong bước này. **Nếu container unhealthy hoặc startup thất bại, rollback ngay**: khôi phục override/env/mount đã lưu (trước ABSENT thì bỏ biến và mount mới), recreate lại cùng service và xác nhận healthy, admin login hoạt động trở lại; không chờ bước kiểm GET. `platform-admin-service` phục vụ chung container với admin login, nên file không đọc được hoặc JSON sai có thể làm sập cả bảng điều khiển admin. Không cần đổi Runtime/Web/DB hoặc migration. Card load một lần: sửa file mà không restart không cập nhật giá trong process.

   **KHÔNG chạy lại `023-prep/dist/release-20261022/api/deploy-s1.sh` sau khi bật rate card**: guard `compose_flags_ok` của script cấm `LIVENTO_COST_RATES_FILE`. Không dùng script release cũ để recreate hoặc rollback thay đổi này; dùng đúng bộ compose và bản override đã lưu ở trên.
5. Kiểm health/startup và route GET bằng operator đã có quyền theo [runbook platform admin](platform-admin.md). Xác nhận `currency=USD`, `rates_version` đúng. Với evidence 600 giây LemonSlice: AVATAR=$1.90. Qwen 1M input + 0.5M output=$0.095; Gemini vẫn unknown. `known_usd` là $1.995 (Qwen + avatar) hoặc $1.90 (Gemini + avatar); TTS/LiveKit/margin vẫn unknown và tổng partial. Đây là fixture test, không phải dữ liệu production hay bằng chứng live thật; không mở live trả phí để smoke test cấu hình.
6. Rollback: khôi phục override/env/mount cũ (khi trước ABSENT thì bỏ biến và mount mới), recreate cùng service; `rates_version=null` và giá unknown trở lại. Không xóa event/không rollback DB. Không để biến còn trỏ tới file đã bỏ.

## Test cục bộ

Từ `cmd/platform-admin-service` với Go 1.26.7+ và module cache sẵn:

```sh
GOWORK=off go test . -run 'TestVendorRateCard20261022|TestRateCard|TestCosts' -count=1
GOWORK=off go test ./... -count=1
GOWORK=off go vet ./...
```

Test load **chính JSON giao**, kiểm giá Qwen/avatar và unknown/partial cho Gemini, alias/provider sai, token thiếu, GPU TTS và LiveKit. Suite hiện có kiểm absent card, strict schema, route/audit và lượng dùng thiếu. Test Postgres cần DB riêng theo hướng dẫn suite; không dùng DB production hoặc cổng 5432 của Anh.

## Chi phí avatar theo khách/gói, VND và biên (costs/tenants)

`GET /costs/tenants` trả thêm `fx` và khối `avatar` cho từng tenant và từng plan: phút avatar đo được, USD theo card, VND, doanh thu ròng trong cửa sổ (đơn đã trả trừ hoàn) và `margin_pct` (chỉ trừ chi phí avatar, chưa trừ LLM/TTS/LiveKit nên là cận trên).

- VND cần trường tùy chọn `"usd_vnd": <tỷ giá>` trong file card (số hữu hạn >= 1). Không có tỷ giá thì VND/biên là `unknown` với lý do `fx_rate_not_configured`; không có giá mặc định. Chủ sở hữu phải cung cấp tỷ giá này; thêm vào card, đổi `version`, restart platform-admin-service (card chỉ đọc lúc khởi động).
- Giá avatar dùng card mới `config/cost-rates/2026-11-10.lemonslice-plan.json`: **$0.164/phút** = đơn giá hiệu dụng khi dùng trong gói (chủ sở hữu chốt 2026-11-10; $100/610 phút = 0,1639). $0.19/phút là giá vượt gói, giữ ở file `2026-10-22.lemonslice-overage.json` để tham khảo (file đó bị test khóa nguyên byte, không sửa). Cả hai chỉ là ước tính theo phút đo được, không phân bổ hóa đơn gói tháng. Kích hoạt: trỏ `LIVENTO_COST_RATES_FILE` tới file mới (thay đường dẫn trong các bước phần trên), card đã có `"usd_vnd": 27500` (version `2026-11-10.2-lemonslice-plan`), rồi restart. Nguồn tỷ giá: workbook `023-prep/BUSINESS_MODEL_2026-11/LIVENTO_BangTinh_Gia_Final.xlsx`, sheet "Giả định chung", ô B10 "Tỷ giá thực tế" = 27500 đ/USD (ghi chú E10: gói LemonSlice $100 = 2.750.000đ, số tiền team thực trả gồm phí thẻ). Schema card nghiêm ngặt, không có trường ghi chú nên nguồn nằm ở đây. Khi tỷ giá thực của team đổi, chủ sở hữu phải cập nhật `usd_vnd`, đổi `version` và restart.
- Biên là `unknown` khi tenant không có đơn trả tiền trong cửa sổ (cửa sổ tối đa 31 ngày; khách mua gói tháng trước cửa sổ sẽ không có doanh thu).
