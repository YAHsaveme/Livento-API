package notification

import (
	"context"
	"fmt"
	"html"
	"strings"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/mailer"
)

type EmailNotifier struct {
	mailer    mailer.Mailer
	recipient string
}

func NewEmailNotifier(sender mailer.Mailer, recipient string) *EmailNotifier {
	return &EmailNotifier{mailer: sender, recipient: strings.TrimSpace(recipient)}
}

func (n *EmailNotifier) Notify(_ context.Context, inquiry domain.Inquiry) error {
	if n.mailer == nil || n.recipient == "" {
		return nil
	}
	body := fmt.Sprintf(
		"<h2>Yêu cầu tư vấn LIVENTO</h2><p><strong>Họ tên:</strong> %s</p><p><strong>Email:</strong> %s</p><p><strong>Điện thoại:</strong> %s</p><p><strong>Doanh nghiệp:</strong> %s</p><p><strong>Chủ đề:</strong> %s</p><p><strong>Nội dung:</strong><br>%s</p>",
		html.EscapeString(inquiry.FullName), html.EscapeString(inquiry.Email),
		html.EscapeString(inquiry.Phone), html.EscapeString(inquiry.Company),
		html.EscapeString(inquiry.Topic), html.EscapeString(inquiry.Message),
	)
	return n.mailer.SendEmail([]string{n.recipient}, "Yêu cầu tư vấn LIVENTO", body)
}
