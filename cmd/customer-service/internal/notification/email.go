package notification

import (
	"context"
	"strings"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/emailkit"
	"github.com/livento/livento/pkg/mailer"
)

// EmailNotifier tells the team about a new consultation request submitted on the website.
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
	subject, msg := renderInquiry(inquiry)
	return emailkit.Send(n.mailer, []string{n.recipient}, subject, msg, emailkit.BrandFromEnv())
}

// renderInquiry: every field is visitor-supplied text, so emailkit escapes it and the subject keeps only a short,
// single-line name.
func renderInquiry(inquiry domain.Inquiry) (string, emailkit.Message) {
	name := cleanSubject(inquiry.FullName)
	if runes := []rune(name); len(runes) > 50 {
		name = string(runes[:49]) + "…"
	}
	subject := "[Livento] Yêu cầu tư vấn mới"
	if name != "" {
		subject += " từ " + name
	}
	return subject, emailkit.Message{
		Title:     "Yêu cầu tư vấn mới",
		Preheader: "Một khách vừa gửi yêu cầu tư vấn trên website.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Một khách vừa gửi yêu cầu tư vấn trên website Livento."),
			emailkit.Facts(
				"Họ tên", inquiry.FullName,
				"Email", inquiry.Email,
				"Điện thoại", inquiry.Phone,
				"Doanh nghiệp", inquiry.Company,
				"Chủ đề", inquiry.Topic,
			),
			emailkit.Callout(inquiry.Message),
		},
	}
}
