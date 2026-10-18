package mailer

import (
	"context"
	"fmt"

	"gopkg.in/gomail.v2"
)

// Mailer defines the interface for sending emails.
type Mailer interface {
	SendEmail(to []string, subject string, body string) error
}

// ContextMailer is a Mailer that can also bound a send by a deadline. A queue worker handing a message
// to an unresponsive SMTP server must use it.
type ContextMailer interface {
	Mailer
	SendEmailContext(ctx context.Context, to []string, subject string, body string) error
}

type smtpMailer struct {
	host     string
	port     int
	username string
	password string
	sender   string
}

// NewSMTPMailer creates a new Mailer that uses SMTP. The concrete value also satisfies ContextMailer,
// so a caller that needs a deadline can keep the result as one; callers that only send inline are
// unaffected.
func NewSMTPMailer(host string, port int, username, password, sender string) ContextMailer {
	return &smtpMailer{
		host:     host,
		port:     port,
		username: username,
		password: password,
		sender:   sender,
	}
}

func (m *smtpMailer) SendEmail(to []string, subject string, body string) error {
	return m.deliver(m.message(to, subject, body))
}

func (m *smtpMailer) message(to []string, subject string, body string) *gomail.Message {
	msg := gomail.NewMessage()
	msg.SetHeader("From", m.sender)
	msg.SetHeader("To", to...)
	msg.SetHeader("Subject", subject)
	msg.SetBody("text/html", body)
	return msg
}

func (m *smtpMailer) deliver(msg *gomail.Message) error {
	dialer := gomail.NewDialer(m.host, m.port, m.username, m.password)
	if err := dialer.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send email: %w", err)
	}
	return nil
}
