# Pricing packs — reviewer fixes and local verification

## Vòng sửa P1 hoàn sai lô — 2026-10-26, nền `106e8ad`

Đã sửa gốc bằng phân bổ theo đoạn thời gian, commit local trên
`feat/pricing-packs-20261025`; không push, SSH, deploy hoặc đổi env production.

- TDD trên PostgreSQL thật: trước khi sửa, ca bỏ 30 phút đầu phiên trả legacy
  thành 3.600.000ms thay vì 1.800.000ms; ca bỏ giữa cũng fail. Sau sửa, phần
  billable còn lại giữ nguyên lô đã trừ; chỉ đoạn bị loại được hoàn đúng lô đó,
  kể cả lô đã hết hạn. Phần thời gian mới dùng FEFO theo thời điểm của đoạn.
- Migration additive `000090_credit_lot_segments`: bảng đoạn có forced RLS,
  `tenant_isolation`, kiểm tra thời lượng mili giây và khóa phiên; cờ
  `segment_tracking` phân biệt dữ liệu có/không có lịch sử thời gian. Up lặp và
  up/down/up qua thật; down no-op. Không đổi số dư hay suy diễn đoạn cho dữ liệu cũ.
- Phiên cũ thiếu đoạn giữ tổng phân bổ theo lô khi tổng thời lượng không đổi;
  khi giảm, hoàn lô gốc có hạn sớm nhất trước một cách bảo thủ; chỉ phần tăng
  mới được phân bổ. Baseline `legacy_billed_ms` trước rollout giữ hành vi cũ.
  Không thể khôi phục chính xác đoạn lịch sử vốn chưa được lưu.
- Thiếu hoặc lệch tổng segment/aggregate ở phiên đã tracking thì settlement
  trả lỗi và rollback, không tự tái phân bổ tiền. Tenant lock hiện có tuần tự hóa
  các phiên đồng thời. Ledger vẫn append-only, cùng transaction với lots/segments.
- Test mới gồm bỏ đầu/giữa/cuối/toàn bộ, kéo dài sau expiry, nhiều lô xen kẽ,
  settle lặp, hai phiên cùng tenant đồng thời, correction qua intake/ledger thật,
  baseline cũ, aggregate cũ, migration, RLS và fail-closed khi mất provenance.

| Lượt cuối, Go 1.26.7, tính cả subtest | Pass | Fail | Skip |
| --- | ---: | ---: | ---: |
| usage-service | 218 | 0 | 0 |
| customer-service | 163 | 0 | 15 |
| platform-admin-service | 1228 | 0 | 51 |
| pkg | 327 | 0 | 0 |
| TestPlatformAdminPostgres riêng | 9 | 0 | 0 |
| **Tổng** | **1945** | **0** | **66** |

**128 test PostgreSQL cấp cao nhất đã chạy thật:** usage 71, customer 40,
admin 16 và một test admin business riêng (không cộng subtest vào số 128).
Gồm M4 restricted-role/concurrency/fence, M5 outbox/balance notice và go-live check.
Các suite pricing bắt buộc không skip. 66 skip là các fixture/feature ngoài
pricing chưa bật URL tương ứng, gồm completion/contact/inbox/support/profile,
các đợt migration/admin khác, gateway Docker và preview; không coi chúng là pass.

Chỉ kết nối PostgreSQL tại `127.0.0.1:55432`. Usage/customer/M5 dùng
`livento_018_pricing_r1` tạo lại từ `livento_018_pricing_final`; M5 dùng superuser,
usage dùng app NOSUPERUSER/NOBYPASSRLS. M4 dùng DB disposable `livento_028_verify`
theo allowlist cứng của suite; admin business chạy riêng trên DB đó với đầy đủ
90 migrations và reader/auditor hạn chế. `gofmt`, `go vet ./...` cả bốn module,
`git diff --check` và kiểm tra LF đều qua. Log JSON local nằm ngoài worktree
ở `.tmpbase/segments-*-tests.json`; không đưa thông tin kết nối bí mật vào commit.

Thứ tự bắt buộc: dừng/drain writers cũ → **000089 rồi 000090 và grants** →
bản mới hiểu segment → đối soát → activation. Sau khi tracking, chỉ rollback
về writer hiểu segment. Chưa smoke PayOS/Runtime thật trên staging; không thể
chứng minh việc dừng mọi writer production bằng test local.

Các phần bên dưới ghi lại lượt sửa và kiểm chứng trước đó.

Trạng thái ngày 2026-10-26: đã xử lý P1-1, P1-2, P1-3 và P2-a/b/c trong working tree của nhánh `feat/pricing-packs-20261025`, trên nền `508d2b5`. Đây là thay đổi local; chưa push hoặc deploy.

## Các lỗi đã xử lý

- **P1-1:** settlement dùng lưới mili giây nhất quán: `available_at` làm tròn lên, `expires_at` làm tròn xuống. Mỗi vòng tiến cursor hoặc trả lỗi có kiểm soát; có trần vòng lặp. Không bỏ mất mili giây phân bổ ở ranh giới micro giây. Repro chính xác của reviewer tại T+30.000001s có legacy đã chạy trên PostgreSQL. Test đối chứng trên HEAD cũ timeout sau 12 giây; bản sửa qua và tổng allocation bằng 60.000ms, kể cả khi chạy lại settlement.
- **P1-2:** quét mọi lô để tìm mốc khả dụng tiếp theo, chia cửa sổ tại mốc đó và hạn lô được chọn, rồi chọn FEFO lại. Repro legacy 600.000ms, gói ngày khả dụng T+30s, settle [T,T+60s) tiêu đúng 30.000ms mỗi lô. HEAD cũ thất bại với legacy còn 540.000ms thay vì 570.000ms. Có thêm nhiều lô, mua giữa phiên, hết hạn giữa phiên, availability/expiry trùng cuối cửa sổ và micro giây.
- **P1-3(a):** chọn cutover có dừng ghi theo yêu cầu cập nhật. Phải dừng/drain TẤT CẢ bản cũ của usage-service/customer-service/platform-admin-service, kể cả worker/cron và transaction đang chạy, TRƯỚC migration và trước khi bản mới chụp legacy. Snapshot ledger/meter và đọc/ghi lô đã ở cùng transaction dưới khóa tenant. Bản mới duy trì ledger và lots nguyên tử; không cần tự cấp bù delta nếu không còn writer cũ. Runbook có truy vấn đối soát chỉ đọc, yêu cầu dừng cutover khi lệch; không tự sửa ledger hay cấp bù mù. **Không hỗ trợ writer cũ/mới chạy chung sau snapshot.**
- **P1-3(b):** migration seed bốn gói mới với cả hai cờ bán FALSE; không tắt gói cũ. Chỉ chạy `scripts/activate-credit-packs-v1.sql` sau khi mọi replica đã hiểu expiry. Script kiểm tra định nghĩa phút/hạn, bật bốn gói mới rồi tắt topup cũ trong cùng transaction, có khóa catalog và chạy lại an toàn. Đơn pending cũ giữ snapshot không hạn.
- **P2-a:** up idempotent cho cột/bảng/index/function/trigger/policy và seed. Down cố ý không xóa schema hay lịch sử tiền/phút. Test PostgreSQL up → down → up → up giữ nguyên lô có hạn và số dư, không mở gói mới hoặc đóng gói cũ.
- **P2-b:** chỉ số merchant ít số dư dùng remaining của lô đã khả dụng, chưa hết hạn; tài khoản chưa snapshot dùng net ledger không hạn. Nợ được chặn ở zero như summary. Đây là snapshot ví HIỆN TẠI, độc lập cửa sổ lịch sử; reason/golden/contract đã cập nhật rõ. View security-barrier và allowlist reader được cập nhật; test reader hạn chế xác nhận lô hết hạn đúng tại thời điểm quan sát không còn được tính.
- **P2-c:** admin summary giữ `lots` và `nearest_expires_at`, gồm các trường grant/remaining/availability/expiry và NULL cho lô không hạn. Test HTTP admin xác nhận không bị loại trường.

Notice khởi tạo legacy trong savepoint khi cần. Fixture M5/go-live được chuyển sang đường ghi ledger/lô mới; không giả lập writer cũ sau snapshot. Fixture tranh chấp email outbox dùng cơ chế isolate sẵn có để không nhận nhầm email do test producer trước đó để lại. Email dài của fixture là duy nhất giữa các lần chạy.

## Kiểm chứng thực tế

Toàn bộ lệnh Go chạy trong `D:/LiventoWorkspace/wt-pricing-api`, `GOWORK=off`, Go 1.26.7 từ đường dẫn tools được chỉ định. GOCACHE/GOTMPDIR/TMP đặt ngoài repo. PostgreSQL thật chỉ dùng `127.0.0.1:55432`; đã khởi động lại đúng cụm `pricing-pgdata-copy` khi cổng chưa chạy.

| Module / lượt kiểm tra cuối | Pass | Fail | Skip |
| --- | ---: | ---: | ---: |
| usage-service | 206 | 0 | 0 |
| customer-service, DB tạo lại trước suite | 122 | 0 | 15 |
| platform-admin-service | 1228 | 0 | 51 |
| pkg | 327 | 0 | 0 |
| TestPlatformAdminPostgres riêng, gồm business metrics và golden | 9 | 0 | 0 |
| **Tổng, tính cả subtest** | **1892** | **0** | **66** |

- **121 test PostgreSQL cấp cao nhất đã chạy qua thật** (64 usage, 40 customer, 16 admin và một test admin tổng hợp riêng; các subtest không cộng vào số 121). Gồm đúng repro P1-1/P1-2, FEFO/correction, RLS, M4 restricted-role/concurrency/fence, M5 balance notice và `TestPostgresGoLiveCheckMatchesTheLeaseAvailability`. Không test pricing bắt buộc nào còn skip.
- DB usage/customer thử là `livento_018_pricing_r1`, tạo lại từ template `livento_018_pricing_final`; tạo lại trước lượt customer cuối để không tái dùng fixture cũ. URL M5 là SUPERUSER, URL app usage là NOSUPERUSER/NOBYPASSRLS.
- DB `livento_028_verify` được tạo mới, áp đầy đủ 89 up migrations trong transaction, có reader/auditor hạn chế đúng theo tên database. Bộ M4 dùng DB này (không dùng role suffix kế thừa từ một database clone). `TestPlatformAdminPostgres` qua toàn bộ tám subtest, gồm business/golden và kiểm tra reader không thoát quyền.
- Trên DB mới đủ 89 migration, xác nhận cả bốn gói mới có `is_active=false`, `checkout_enabled=false`. 000089 được áp lặp lại thành công; test activation chạy script hai lần và xác nhận topup cũ đã tắt, bốn gói mới đúng giá/phút/hạn.
- `gofmt`, `go vet ./...` cho cả bốn module và `git diff --check` đều qua. File task lưu LF, không chứa thông tin kết nối bí mật.
- 66 skip là fixture/feature ngoài phạm vi pricing: authoring/avatar, A2/A3/A4 và migration round-trip admin khác, gateway Docker, completion/contact/inbox/support, preview. Không tuyên bố các suite đó đã được kiểm chứng trong lượt này.

## Giới hạn và thứ tự triển khai

Xem [contract](../contracts/credit-packs-v1.md) và [runbook](../runbooks/live-credit-ledger.md). Thứ tự bắt buộc: dừng/drain mọi writer CŨ → migration/grants → chạy usage mới rồi customer/admin mới → đối soát → activation SQL bật gói mới và tắt topup cũ → mở lại checkout/dispatch.

Không SSH, không đổi env production, không push/deploy. Chưa smoke PayOS và Runtime thật trên staging. Cần xác nhận việc dừng hết replica/worker cũ trong môi trường triển khai; không thể chứng minh điều đó bằng test local. Không rollback về usage binary không hiểu expiry sau khi đã có lô mới. Trial vẫn là admin-only 10 phút, mặc định 14 ngày; việc chọn khoảng 12 tài khoản thuộc vận hành.
