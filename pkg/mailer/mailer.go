package mailer

import (
	"context"
	"fmt"
	"net/mail"
	"strings"

	"gopkg.in/gomail.v2"
)

// Mailer defines the interface for sending emails.
type Mailer interface {
	SendEmail(to []string, subject string, body string) error
}

// MultipartMailer is an optional capability: send one message that carries both the HTML and its plain-text
// alternative (multipart/alternative). Mail clients that cannot or will not show HTML still read it, and spam
// filters like messages that have both. Callers that hold a plain Mailer fall back to HTML only.
type MultipartMailer interface {
	SendEmailMultipart(to []string, subject, html, text string) error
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

// SendEmailMultipart sends the HTML body with its plain-text alternative.
func (m *smtpMailer) SendEmailMultipart(to []string, subject, html, text string) error {
	return m.deliver(m.multipartMessage(to, subject, html, text))
}

// multipartMessage is message() plus a text/plain part first (the order multipart/alternative requires: the last
// part is the preferred one). An empty text gives the HTML-only message.
func (m *smtpMailer) multipartMessage(to []string, subject, html, text string) *gomail.Message {
	if strings.TrimSpace(text) == "" {
		return m.message(to, subject, html)
	}
	msg := gomail.NewMessage()
	m.setFrom(msg)
	msg.SetHeader("To", to...)
	msg.SetHeader("Subject", subject)
	msg.SetBody("text/plain", text)
	msg.AddAlternative("text/html", html)
	return msg
}

func (m *smtpMailer) message(to []string, subject string, body string) *gomail.Message {
	msg := gomail.NewMessage()
	m.setFrom(msg)
	msg.SetHeader("To", to...)
	msg.SetHeader("Subject", subject)
	msg.SetBody("text/html", body)
	return msg
}

// setFrom writes the From header. A sender with a display name ("Livento Việt <noreply@x.vn>") is split into name and
// address so the name is encoded on its own (RFC 2047) and the address stays a plain address; a sender that does not
// parse is passed through as given.
func (m *smtpMailer) setFrom(msg *gomail.Message) {
	if parsed, err := mail.ParseAddress(m.sender); err == nil {
		msg.SetAddressHeader("From", parsed.Address, parsed.Name)
		return
	}
	msg.SetHeader("From", m.sender)
}

func (m *smtpMailer) deliver(msg *gomail.Message) error {
	dialer := gomail.NewDialer(m.host, m.port, m.username, m.password)
	if err := dialer.DialAndSend(msg); err != nil {
		return fmt.Errorf("failed to send email: %w", err)
	}
	return nil
}
