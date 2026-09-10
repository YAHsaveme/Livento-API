package notification

import (
	"context"
	"fmt"
	"html"

	"github.com/livento/livento/cmd/tenant-service/internal/domain"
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
	subject := "LIVENTO - Lời mời tham gia workspace " + delivery.WorkspaceName
	body := fmt.Sprintf(`
<h2>Bạn được mời tham gia LIVENTO</h2>
<p>Workspace: <strong>%s</strong></p>
<p>Vai trò: <strong>%s</strong></p>
<p><a href="%s">Chấp nhận lời mời</a></p>
<p>Liên kết hết hạn lúc %s. Không chia sẻ liên kết này cho người khác.</p>`,
		html.EscapeString(delivery.WorkspaceName), html.EscapeString(delivery.Role),
		html.EscapeString(delivery.AcceptURL), delivery.ExpiresAt.Format("02/01/2006 15:04 MST"))
	return n.mailer.SendEmail([]string{delivery.Email}, subject, body)
}
