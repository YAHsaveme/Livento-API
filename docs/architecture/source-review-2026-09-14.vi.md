# Rà soát nguồn ngày 14/09/2026

Đây là hồ sơ nghiên cứu và backlog; không phải xác nhận các API đã chạy production.

## TikTok

[Changelog TikTok for Developers](https://developers.tiktok.com/docs/en/changelog) được kiểm tra ngày 14/09; mục mới nhất được đọc là 25/08/2026 về hướng dẫn phụ thuộc Login Kit của Data Portability. Changelog không bao quát mọi thay đổi sản phẩm. GitHub REST trả head của [Business SDK](https://github.com/tiktok/tiktok-business-api-sdk/commit/f809c396520df2d7b201a9ccc5378d822b728ed3) là f809c396520df2d7b201a9ccc5378d822b728ed3, ngày 27/02/2026. SDK Business không thay thế hợp đồng TikTok Shop.

Các tài liệu seller token và Event API đã đọc trong cùng ngày được ghi ở [runbook Shop](../runbooks/tiktok-shop-authorization.md). Ưu tiên triển khai vẫn là grant dùng chung theo seller, lifecycle webhook và đồng bộ subscription trước nghiệp vụ order/product. Chưa có bằng chứng LIVE production canary.

## YouTube: bổ sung tiêu chí cho M01

[Analytics changelog ngày 09/09](https://developers.google.com/youtube/analytics/revision_history) làm rõ dữ liệu trễ 48–72 giờ, end-date bị cắt về ngày đã xử lý xong, monetary scope/YPP và lỗi tổ hợp truy vấn không hỗ trợ. Mục 13/09 bổ sung báo cáo content-owner references v1.1; chưa áp dụng cho phạm vi bán lẻ hiện tại.

[Data API changelog](https://developers.google.com/youtube/v3/revision_history) ghi thay đổi public view counting ngày 27/08, thumbnail fhd/qhd/uhd ngày 11/09, và loại tài liệu messageDeletedEvent/messageRetractedEvent vì API không trả chúng. [Live changelog](https://developers.google.com/youtube/v3/live/revision_history) ghi categoryId và lỗi monetization 412/503 trong tháng 08.

Backlog chưa triển khai:

- M01-DATA: lưu loại metric, nguồn, khoảng ngày thực nhận và thời điểm đọc; UI thể hiện độ trễ, phân biệt public views với engaged metrics, không tự suy ra doanh thu từ views. Kiểm thử phản hồi end-date bị cắt và quyền monetary bị từ chối.
- M01-CHAT: kiểm chứng streamList/resume bằng hợp đồng hiện tại; không cam kết đồng bộ xóa chat dựa trên hai event không được trả.
- M01-MEDIA: chọn thumbnail theo kích thước có thật và fallback; ánh xạ lỗi LIVE có nguyên nhân rõ ràng, retry có giới hạn đối với lỗi tạm thời.

## Nguồn chưa xác minh đủ trong lượt rà soát

[Meta changelog](https://developers.facebook.com/docs/graph-api/changelog/) và [Shopee Open Platform](https://open.shopee.com/) trả lỗi qua công cụ web; [Lazada](https://open.lazada.com/doc/doc.htm) và [Zalo](https://developers.zalo.me/docs) chỉ trả nội dung rỗng/shell. Không kết luận các nguồn này không có thay đổi. Cần đọc portal bằng browser hoặc tài khoản được cấp quyền ở lượt tiếp theo trước triển khai API tương ứng.

`python scripts/verify-ai-contracts.py` chạy lại thành công: 4 schema, 60 operation, local references và embedded catalog khớp. Kiểm tra này không chứng minh upstream AI đang chạy hoặc mọi tương tác end-to-end đã được kiểm thử. Không sửa repository AI.

## Skill và MiroFish

GitHub REST ngày 14/09 trả các commit trùng hồ sơ ngày 12/09 cho ECC, Toolsai/auto-skill, MaTriXy/auto-skill, ECNU-ICALK/AutoSkill, midudev/autoskills và Kritt-ai/open-kritt. npm registry vẫn trả autoskills 0.3.6. Lượt này đối chiếu phiên bản; không chạy lại toàn bộ hash audit cũ.

[MiroFish](https://github.com/666ghj/MiroFish/tree/39d849138ef254f6c737ab4c4705e5545dbe31d4) có head 39d849138ef254f6c737ab4c4705e5545dbe31d4 (03/09/2026). Cây GitHub recursive không bị cắt và không có SKILL.md. Backend là Flask/Python 3.11–3.12, frontend Vue/Vite; cấu hình yêu cầu LLM và Zep Cloud. Đây là ứng dụng mô phỏng, không cung cấp quyền truy cập TikTok thật.

Đã tạo skill Codex cục bộ `mirofish` trong thư viện dùng chung, với tài liệu provenance và hướng dẫn đánh giá/tích hợp theo kiến trúc từng dự án. Đây là skill do Codex viết, không phải gói skill chính chủ. Chưa cài/chạy runtime MiroFish, chưa gửi dữ liệu khách hàng và chưa có tính năng mô phỏng trong Livento.

Automation hiện hữu đã thêm nguồn MiroFish vào kiểm tra thứ Hai 09:00; vẫn chỉ đọc nguồn skill và đề xuất cập nhật, không tự nâng cấp skill/runtime toàn cục. Yêu cầu cập nhật tự động hoàn toàn chưa được đáp ứng bằng cơ chế này; không diễn giải lịch kiểm tra thành updater đã hoạt động.

Nếu triển khai mô phỏng sau các ưu tiên TikTok, cần adapter API riêng, job theo tenant, nguồn dữ liệu được phép, giới hạn chi phí và UI hiển thị rõ kết quả giả định. Tách kết quả mô phỏng khỏi analytics quan sát thực tế; không thay runtime AI hiện có chỉ để đưa MiroFish vào sản phẩm.
