package usecase

import (
	"log/slog"
	"strings"
	"time"

	"github.com/livento/livento/pkg/emailkit"
)

// The account emails. All of them are best effort: a mail that cannot be sent is logged (without the address or the
// code) and never fails the operation that caused it. They share the Livento layout (pkg/emailkit).

func (u *authUsecase) sendMail(email, subject string, msg emailkit.Message, kind string) {
	if u.mailer == nil || strings.TrimSpace(email) == "" {
		return
	}
	if err := emailkit.Send(u.mailer, []string{email}, subject, msg, emailkit.BrandFromEnv()); err != nil {
		slog.Error("account mail failed", "error_kind", "mail_send", "mail", kind)
	}
}

// greeting is "Xin chào <name>," or a plain "Xin chào," when the account has no name.
func greeting(fullName string) string {
	if name := strings.TrimSpace(fullName); name != "" {
		return "Xin chào " + name + ","
	}
	return "Xin chào,"
}

// sendResetOTP mails the password reset code. The code is not put in the subject (it would show on lock screens).
func (u *authUsecase) sendResetOTP(email, otp string) {
	u.sendMail(email, "[Livento] Mã xác nhận đặt lại mật khẩu", emailkit.Message{
		Title:     "Mã xác nhận đặt lại mật khẩu",
		Preheader: "Mã của bạn có hiệu lực trong 5 phút.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Bạn vừa yêu cầu đặt lại mật khẩu tài khoản Livento. Hãy nhập mã dưới đây để xác nhận:"),
			emailkit.Code(otp),
			emailkit.Callout("Mã có hiệu lực trong 5 phút và chỉ dùng được một lần. Không chia sẻ mã này cho bất kỳ ai, kể cả nhân viên Livento."),
		},
		Note: "Nếu bạn không yêu cầu đặt lại mật khẩu, hãy bỏ qua email này. Mật khẩu của bạn vẫn an toàn.",
	}, "reset_otp")
}

// sendPasswordChanged tells the account owner the password changed (a security notice: it carries no secret).
func (u *authUsecase) sendPasswordChanged(email, fullName string) {
	brand := emailkit.BrandFromEnv()
	u.sendMail(email, "[Livento] Mật khẩu của bạn đã được thay đổi", emailkit.Message{
		Title:     "Mật khẩu đã được thay đổi",
		Preheader: "Mật khẩu tài khoản Livento của bạn vừa được thay đổi.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph(greeting(fullName)),
			emailkit.Paragraph("Mật khẩu tài khoản Livento của bạn vừa được thay đổi và mọi phiên đăng nhập cũ đã được đăng xuất."),
			emailkit.Facts("Thời điểm", time.Now().In(vietnamTime()).Format("15:04 02/01/2006")),
			emailkit.Callout("Nếu không phải bạn thực hiện, hãy đặt lại mật khẩu ngay bằng nút bên dưới và liên hệ chúng tôi theo số điện thoại ở cuối email."),
		},
		Button: &emailkit.Button{Label: "Đặt lại mật khẩu", URL: brand.WebURL + "/quen-mat-khau"},
	}, "password_changed")
}

// sendWelcome greets a new account and points at the first steps.
func (u *authUsecase) sendWelcome(email, fullName string) {
	brand := emailkit.BrandFromEnv()
	u.sendMail(email, "[Livento] Chào mừng bạn đến với Livento", emailkit.Message{
		Title:     "Chào mừng bạn đến với Livento",
		Preheader: "Tài khoản của bạn đã sẵn sàng. Đây là ba bước để phát phiên live đầu tiên.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph(greeting(fullName)),
			emailkit.Paragraph("Cảm ơn bạn đã đăng ký Livento. Tài khoản của bạn đã sẵn sàng. Để phát phiên live đầu tiên, bạn chỉ cần ba bước:"),
			emailkit.Facts(
				"Bước 1", "Kết nối Page Facebook của bạn",
				"Bước 2", "Thêm sản phẩm bạn muốn giới thiệu",
				"Bước 3", "Chọn người dẫn AI, duyệt kịch bản và phát live",
			),
		},
		Button: &emailkit.Button{Label: "Mở Studio", URL: brand.StudioURL()},
		Note:   "Cần hỗ trợ? Hãy gọi cho chúng tôi theo số điện thoại ở cuối email.",
	}, "welcome")
}

func vietnamTime() *time.Location {
	if location, err := time.LoadLocation("Asia/Ho_Chi_Minh"); err == nil {
		return location
	}
	return time.FixedZone("ICT", 7*3600)
}
