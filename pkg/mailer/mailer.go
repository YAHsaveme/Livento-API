package mailer

import (
	"fmt"

	"gopkg.in/gomail.v2"
)

// Mailer defines the interface for sending emails.
type Mailer interface {
	SendEmail(to []string, subject string, body string) error
}

type smtpMailer struct {
	host     string
	port     int
	username string
	password string
	sender   string
}

// NewSMTPMailer creates a new Mailer that uses SMTP.
func NewSMTPMailer(host string, port int, username, password, sender string) Mailer {
	return &smtpMailer{
		host:     host,
		port:     port,
		username: username,
		password: password,
		sender:   sender,
	}
}

func (m *smtpMailer) SendEmail(to []string, subject string, body string) error {
	msg := gomail.NewMessage()
	msg.SetHeader("From", m.sender)
	msg.SetHeader("To", to...)
	msg.SetHeader("Subject", subject)
	msg.SetBody("text/html", body)

	dialer := gomail.NewDialer(m.host, m.port, m.username, m.password)

	if err := dialer.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send email: %w", err)
	}

	return nil
}
