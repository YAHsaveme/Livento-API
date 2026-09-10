# Báo cáo và xử lý vấn đề bảo mật

Không đăng thông tin khai thác, token, khóa bí mật hoặc dữ liệu khách hàng lên issue/PR công khai. Người có quyền truy cập repository gửi báo cáo riêng cho người phụ trách được ghi trong [.github/CODEOWNERS](.github/CODEOWNERS) qua kênh nội bộ đã được tổ chức xác nhận. Nếu repository đã bật GitHub Private Vulnerability Reporting, dùng mục **Security → Report a vulnerability**.

Báo cáo cần có phiên bản/commit, thành phần bị ảnh hưởng, bước tái hiện tối thiểu, tác động và bằng chứng đã che dữ liệu nhạy cảm. Dừng thử nghiệm khi có nguy cơ làm thay đổi dữ liệu hoặc gián đoạn dịch vụ; dùng môi trường được phép.

Người phụ trách xác nhận phạm vi, phân công xử lý, bổ sung kiểm thử hồi quy và ghi lại phiên bản sửa. Nếu lộ credential, thực hiện quy trình thu hồi/thay khóa của môi trường liên quan. Phát hành sửa lỗi phải kiểm tra cả Web, API và hợp đồng AI chịu ảnh hưởng.

File này không tự bật tính năng bảo mật GitHub và không xác lập SLA phản hồi. Tổ chức cần chỉ định địa chỉ/kênh báo cáo chính thức, đội trực, thời hạn phản hồi và chính sách hỗ trợ phiên bản trước khi phát hành công khai. Không đưa email hoặc cam kết chưa được xác nhận vào tài liệu.

Tham khảo: [GitHub private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/working-with-repository-security-advisories/privately-reporting-a-security-vulnerability).
