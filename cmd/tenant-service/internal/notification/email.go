package notification

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
	"github.com/livento/livento/pkg/emailkit"
	"github.com/livento/livento/pkg/mailer"
)

type EmailNotifier struct {
	mailer mailer.Mailer
}

func NewEmailNotifier(sender mailer.Mailer) *EmailNotifier {
	return &EmailNotifier{mailer: sender}
}

func (n *EmailNotifier) SendWorkspaceInvitation(_ context.Context, delivery domain.InvitationDelivery) error {
	if n == nil || n.mailer == nil {
		return fmt.Errorf("invitation mailer is not configured")
	}
	subject, msg := RenderInvitation(delivery)
	return emailkit.Send(n.mailer, []string{delivery.Email}, subject, msg, emailkit.BrandFromEnv())
}

// RenderInvitation builds the invitation subject and message. The workspace name is chosen by another tenant, so it
// is escaped in the body and kept to one short line in the subject.
func RenderInvitation(delivery domain.InvitationDelivery) (string, emailkit.Message) {
	name := oneLine(delivery.WorkspaceName, 60)
	subject := "[Livento] Lời mời tham gia workspace"
	if name != "" {
		subject += " " + name
	}
	expires := delivery.ExpiresAt.In(vietnamTime()).Format("15:04 02/01/2006")
	return subject, emailkit.Message{
		Title:     "Bạn được mời tham gia Livento",
		Preheader: "Lời mời tham gia workspace " + name + " với vai trò " + roleLabel(delivery.Role) + ".",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Bạn nhận được lời mời cùng làm việc trên Livento, nền tảng livestream bán hàng với KOL AI."),
			emailkit.Facts(
				"Workspace", delivery.WorkspaceName,
				"Vai trò", roleLabel(delivery.Role),
				"Hết hạn lúc", expires,
			),
			emailkit.Callout("Liên kết dành riêng cho bạn. Không chia sẻ liên kết này cho người khác."),
		},
		Button: &emailkit.Button{Label: "Chấp nhận lời mời", URL: delivery.AcceptURL},
		Note:   "Nếu bạn không biết ai đã mời bạn, hãy bỏ qua email này.",
	}
}

// roleLabel names a role the way the Studio does.
func roleLabel(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "owner":
		return "Chủ sở hữu"
	case "admin":
		return "Quản trị viên"
	case "member":
		return "Thành viên"
	default:
		return strings.TrimSpace(role)
	}
}

// oneLine collapses whitespace and control characters (no header injection) and shortens to max runes.
func oneLine(value string, max int) string {
	cleaned := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, value)), " ")
	if runes := []rune(cleaned); len(runes) > max {
		return string(runes[:max-1]) + "…"
	}
	return cleaned
}

func vietnamTime() *time.Location {
	if location, err := time.LoadLocation("Asia/Ho_Chi_Minh"); err == nil {
		return location
	}
	return time.FixedZone("ICT", 7*3600)
}
