package emailkit

import "github.com/livento/livento/pkg/mailer"

// Send renders the message and sends it with its plain-text alternative when the mailer supports it
// (the SMTP mailer does); any other Mailer receives the HTML only.
func Send(m mailer.Mailer, to []string, subject string, msg Message, brand Brand) error {
	htmlBody, textBody := msg.Render(brand)
	if multipart, ok := m.(mailer.MultipartMailer); ok {
		return multipart.SendEmailMultipart(to, subject, htmlBody, textBody)
	}
	return m.SendEmail(to, subject, htmlBody)
}
