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

// SendEmailContext sends the message but returns as soon as ctx is done.
//
// gomail's Dialer has no timeout field: Dial() uses a hard 10s connect timeout and the SMTP dialogue
// after that (MAIL/RCPT/DATA) runs without any deadline, so a server that accepts the connection and
// then stops answering would block the caller forever. Until the dependency exposes a deadline, the
// only place to enforce one is here.
//
// The send runs in its own goroutine so an expiry returns on time. The goroutine is not cancelled —
// it owns a socket gomail does not expose — so a hung exchange leaks one goroutine until the
// connection fails on its own. That is bounded by the server and acceptable for a worker that sends
// one message at a time.
func (m *smtpMailer) SendEmailContext(ctx context.Context, to []string, subject string, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	msg := m.message(to, subject, body)
	go func() { done <- m.deliver(msg) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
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
