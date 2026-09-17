# TikTok publication ledger

## Phạm vi và thứ tự phát hành

Migration `000036_tiktok_publication_ledger` bổ sung lịch sử xuất bản trong database Livento-API; chạy sau các migration trước đó, đặc biệt 000033 và 000035. Sau đó áp dụng `000037_tiktok_publication_webhooks` trước bản backend có projection webhook. Thứ tự triển khai: database, platform-connector-service, Livento Studio. Chưa áp dụng migration vào production trong đợt phát triển này. Không thay đổi dự án AI.

POST `/api/v1/workspaces/{tenantID}/platforms/tiktok/connections/{connectionID}/posts/video/direct` nhận `request_id` UUID do Studio tạo trước khi gửi. Backend lưu yêu cầu theo tenant/connection/request trước khi gọi TikTok; khóa duy nhất ngăn nhiều tiến trình cùng gửi. Cùng khóa và nội dung nhận lại biên nhận đã lưu; đổi nội dung với cùng khóa trả 409 `PUBLICATION_CONFLICT`. Client cũ không gửi khóa được cấp UUID mới, nên không được hưởng chống trùng giữa những lần gửi độc lập. Thành công trả 202 cùng request_id/publish_id.

Nếu không chắc TikTok đã nhận yêu cầu hoặc lưu biên nhận thất bại, trả 409 `PUBLICATION_OUTCOME_UNKNOWN`; không tự gọi lại endpoint tạo bài. SUBMITTING quá hai phút được hiển thị là OUTCOME_UNKNOWN, không bị xóa hay mở lại để gửi. Đây là chống gửi lặp theo yêu cầu, không phải bảo đảm exactly-once khi provider đã nhận nhưng tiến trình chết trước khi ghi biên nhận. Không suy luận TikTok đã từ chối chỉ vì HTTP timeout.

## Dữ liệu và quyền

GET `/api/v1/workspaces/{tenantID}/platforms/tiktok/connections/{connectionID}/posts` trả tối đa 50 mục, cursor UUID và next_cursor. Kiểm tra tenant/connection áp dụng cả cursor. Thành viên workspace xem lịch sử; owner/admin mới gửi hoặc yêu cầu cập nhật từ TikTok. Lịch sử không trả token, payload yêu cầu, actor nội bộ hoặc URL upload. URL upload của FILE_UPLOAD được mã hóa theo tenant/connection/request, chỉ giải mã cho mutation replay trong một giờ đầu; chưa có giao diện upload theo chunk.

Lưu caption, lựa chọn riêng tư, nguồn, trạng thái, biên nhận, tiến độ byte và mã bài công khai dạng chuỗi. Không lưu URL video nguồn. Trạng thái từ Fetch Status được ghi theo thời điểm bắt đầu truy vấn để phản hồi cũ không ghi đè phản hồi mới; trạng thái hoàn tất/thất bại không quay về đang xử lý và byte không giảm.

## Vận hành và giới hạn

Studio mở lịch sử theo nhu cầu, đọc lại database mỗi 30 giây khi phần lịch sử mở và tab hiển thị; thao tác Cập nhật từ TikTok mới truy vấn provider cho một mục. Khi POST mất phản hồi, hook đối chiếu request_id trong trang lịch sử gần nhất, tối đa 12 lần đọc khi tab hiển thị, cách nhau 10 giây. Tìm được publish_id thì tiếp tục kiểm tra trạng thái, không gửi lại bài.

Biên nhận tạo trước migration vẫn truy vấn được qua endpoint trạng thái hiện có nhưng chưa tự nhập lịch sử. Năm Posting webhook đã được chiếu vào ledger và worker recovery, kể cả khi browser đóng. Chưa có scheduler quét provider độc lập khi webhook bị mất; hoàn tất các API photo/inbox/upload và backfill vẫn còn trong backlog.

Khi gặp OUTCOME_UNKNOWN, đối chiếu tài khoản TikTok trước khi tạo yêu cầu mới. Không xóa ledger hoặc đổi request_id để tự động thử lại. Giữ migration bổ sung khi rollback code; chạy down migration sẽ mất lịch sử/chống trùng và chỉ được cân nhắc theo quy trình rollback dữ liệu riêng.

Nguồn chính thức được đối chiếu ngày 13/09/2026: [Direct Post](https://developers.tiktok.com/docs/en/content-posting-api-reference-direct-post), [Get Post Status và Content Posting webhooks](https://developers.tiktok.com/docs/en/content-posting-api-reference-get-video-status). TikTok phân biệt hoàn tất xử lý với việc có mã bài được công khai; UI giữ hai thông tin riêng.


## Bằng chứng kiểm thử ngày 13/09/2026

Gate `scripts/Test-Repository.ps1` đạt 14 module: cấu trúc/format, hợp đồng AI, OpenAPI runtime, test/vet/build. PostgreSQL 16 disposable được bật qua LIVENTO_WEBHOOK_TEST_DATABASE_URL nên integration tests chạy thực tế: cạnh tranh reserve chỉ một thắng, cách ly tenant/account, mã hóa upload capability, thứ tự trạng thái/tiến độ, phân trang 50+2 và SUBMITTING quá hạn. Kiểm thử usecase gồm nhiều lời gọi đồng thời, nội dung đổi cùng khóa, lỗi provider, lỗi lưu biên nhận và lỗi đọc ledger trước khi gửi. YAML OpenAPI local được parse thành công riêng.

Lần gate đầu bị lỗi kết nối do container thử nghiệm cũ không còn tồn tại. Sau khi xác minh và tạo lại container loopback, gate chạy lại thành công; không bỏ qua test, không sửa cấu hình database thật. Browser fixture đã kiểm tra khôi phục biên nhận khi mất phản hồi, bấm lại vẫn chỉ một lần tạo bài, phân quyền đọc, lỗi tải và responsive. Các kiểm chứng không thay thế nghiệm thu với tài khoản TikTok production.


## Projection Content Posting webhook

Hỗ trợ `post.publish.complete`, `post.publish.failed`, `post.publish.inbox_delivered`, `post.publish.publicly_available` và tên chính thức `post.publish.no_longer_publicaly_available`. Cả callback TikTok và callback generic dùng chung projection sau xác thực chữ ký. Mapping lấy từ external_account_id + publish_id duy nhất của ledger, không chọn workspace theo kết nối gần nhất. Webhook đến trước khi ghi receipt được giữ failed để recovery tìm lại mapping; không đoán request_id hoặc tạo bài khác. Không thể phục hồi publish_id đã mất hoàn toàn nếu provider không trả và không có mapping.

Trạng thái hoàn tất không bị sự kiện inbox/failure đến trễ đảo ngược. Completion rõ ràng có thể sửa kết quả failure đã nhận trước đó. Visibility lưu mốc create_time theo từng post_id; sự kiện cũ bị bỏ qua, hai sự kiện đối lập cùng giây ưu tiên không công khai. Chỉ bỏ mã bài liên quan, giữ các mã khác. Post ID số nguyên lớn được đọc chính xác và trả về chuỗi. Phản hồi Fetch Status bắt đầu trước webhook vừa áp dụng không ghi đè nó; truy vấn bắt đầu sau đó có thể cập nhật từ snapshot mới của provider.

Projection không cần token truy cập hay gọi provider. Người bán thấy kết quả qua lịch sử hiện có. Chưa tự replay các event đã đánh dấu processed từ phiên bản cũ khi chúng chưa có projection; replay/backfill lịch sử cần quy trình riêng. Sự kiện thuộc receipt chưa từng được Livento ghi nhận sẽ hết ngân sách recovery rồi giữ failed để điều tra.

Kiểm chứng bổ sung: hai PostgreSQL tests về visibility/polling race và owner/early receipt; ba usecase tests về recovery mapping, JSON post ID/validation và entrypoint chữ ký/dedupe đều qua. Gate toàn backend đã chạy lại với migration 000037. Đây là local integration tests, chưa phải TikTok delivery canary.


## Đối soát tự động khi webhook bị chậm hoặc thất lạc

Áp dụng migration `000038_tiktok_publication_reconciliation` trước khi khởi động phiên bản service này. `TIKTOK_PUBLICATION_RECONCILIATION_ENABLED=true` mặc định bật worker khi cấu hình TikTok client có mặt; có thể tắt worker khi bảo trì. Hạn mức đọc trạng thái dùng chung vẫn hoạt động cho yêu cầu từ Studio. Migration down chỉ dùng khi rollback toàn bộ phiên bản ứng dụng tương ứng.

Worker chỉ xử lý biên nhận có `publish_id`, còn đúng tenant/connection/external account và kết nối active. Bắt đầu sau khoảng 30 giây; kiểm tra tiếp theo sau 30 giây, 1 phút, 2 phút, 4 phút, tăng đến tối đa 1 giờ. Quota bị chặn thì chờ 1 phút. Cửa sổ tự kiểm tra là 72 giờ kể từ khi tạo yêu cầu, là chính sách của Livento, không phải thời hạn xử lý do TikTok cam kết. Hết cửa sổ không đổi trạng thái bài thành thất bại; webhook và nút kiểm tra thủ công vẫn hoạt động. Bài PUBLIC_TO_EVERYONE đã PUBLISH_COMPLETE nhưng chưa có post ID công khai còn được kiểm tra trong cửa sổ này vì có thể đang chờ kiểm duyệt.

Mỗi claim dùng UPDATE với FOR UPDATE SKIP LOCKED, giữ lease 2 phút và số lần claim làm hàng rào chống worker cũ ghi lại lịch mới. Truy vấn (bao gồm refresh token) có timeout 50 giây; thao tác database 5 giây. Service theo dõi readiness của worker, hủy việc khi shutdown và không ghi token hoặc lỗi thô từ nhà cung cấp vào log. Một lỗi provider của một bài chỉ giãn lịch bài đó; lỗi đọc/ghi database làm worker chưa sẵn sàng. Không phát lại lệnh tạo bài khi mất phản hồi; yêu cầu không có publish_id vẫn cần kiểm tra trên TikTok.

Endpoint Fetch Status của TikTok giới hạn 30 requests/phút/user access token: [tài liệu TikTok](https://developers.tiktok.com/doc/content-posting-api-reference-get-video-status). Livento đặt khoảng cách cấp lượt 3 giây, khóa theo external account dùng chung database, áp dụng cho mọi replica, workspace và cả truy vấn từ Studio. Thay token không đặt lại bộ hạn mức. Không lưu access token trong bảng hạn mức. Khi thiếu database hoặc không lấy được lượt, không gọi provider. Cấu hình này không kiểm soát các ứng dụng bên ngoài Livento; lỗi giới hạn từ provider vẫn có thể xảy ra.

API lịch sử bổ sung `last_status_checked_at` (mốc quan sát thành công đã được ledger chấp nhận) và `automatic_check_expired` (biên nhận chưa giải quyết, đã qua cửa sổ 72 giờ). Studio hiển thị mốc kiểm tra và hướng dẫn tiếp theo, vẫn giữ kết quả đã lưu khi việc kiểm tra bị lỗi. API không trả claim ID, token hoặc thông tin khóa nội bộ.

Kiểm thử bổ sung đã chạy: 12 claim đồng thời chỉ một thắng; lease hết hạn được nhận lại, claim cũ không ghi đè; 12 yêu cầu quota cùng tài khoản chỉ một thắng, tài khoản khác không bị chặn; các trạng thái hoàn thành/thất bại/chờ kiểm duyệt, thiếu publish_id, quá 72 giờ, đã ngắt kết nối và thay identity được chọn/bỏ qua đúng trên PostgreSQL 16 tạm thời. Usecase xác nhận đọc qua hạn mức chung, không gửi sang tài khoản đã đổi, lỗi database không gọi provider và backoff không tràn khi nhiều lần thử. Chưa xác nhận với ứng dụng TikTok production.


Kiểm chứng chốt phần đối soát: gate backend đạt 14 module với PostgreSQL test thật bật qua LIVENTO_WEBHOOK_TEST_DATABASE_URL (bao gồm migration 000038). Thêm kiểm thử xuyên suốt worker → usecase → SDK HTTP mô phỏng → PostgreSQL → API lịch sử, không có browser/webhook, trả PUBLISH_COMPLETE và post ID nguyên vẹn. Studio đạt 45 unit/API tests, typecheck/build/PWA; fixture giao diện kiểm tra 360/768/1440 px không tràn ngang, nút lịch sử cao 44 px, hiển thị lần kiểm tra/quá hạn và bỏ cảnh báo quá hạn ngay khi cập nhật thủ công nhận kết quả hoàn tất. OpenAPI local parse thành công. Đây vẫn là kiểm chứng cục bộ; cần canary với ứng dụng/tài khoản TikTok được cấp quyền trước triển khai production.
