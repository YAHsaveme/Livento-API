package mailer

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/gomail.v2"
)

// defaultSendTimeout bounds a send whose context carries no deadline of its own.
const defaultSendTimeout = 60 * time.Second

type messageIDKey struct{}
type plainTextKey struct{}
type attachmentKey struct{}

// Attachment is one file sent with a message (a receipt PDF). The bytes are written as given; the name must already be
// a safe file name (no path, no CR/LF).
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// WithAttachment makes SendEmailContext attach the file to the message.
func WithAttachment(ctx context.Context, a Attachment) context.Context {
	return context.WithValue(ctx, attachmentKey{}, a)
}

// AttachmentFrom returns the attachment carried by ctx (for senders other than SMTP, and for tests).
func AttachmentFrom(ctx context.Context) (Attachment, bool) {
	a, ok := ctx.Value(attachmentKey{}).(Attachment)
	return a, ok
}

func validAttachment(a Attachment) bool {
	return a.Filename != "" && len(a.Filename) <= 200 && !strings.ContainsAny(a.Filename, "\r\n\"/\\") && len(a.Data) > 0 &&
		(a.ContentType == "application/pdf")
}

// WithPlainText makes SendEmailContext send the body as multipart/alternative: the plain text first, the HTML (the
// body argument) as the preferred part.
func WithPlainText(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, plainTextKey{}, text)
}

// WithMessageID makes SendEmailContext stamp the message with a stable Message-ID derived from id. A queue
// worker passes the outbox row id, so a redelivery after an ambiguous failure carries the SAME Message-ID
// and a mail client or server can recognize it as a duplicate.
func WithMessageID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, messageIDKey{}, id)
}

// SendEmailContext sends the message and gives up when ctx is done: the connection itself is closed at that
// moment, so an unresponsive server cannot hold a goroutine or a socket past the deadline.
//
// gomail's Dialer has no timeout and cannot be interrupted, so this path speaks SMTP itself (net/smtp over a
// connection we own) and reuses gomail only to build the message. The behaviour mirrors gomail.Dialer: implicit
// TLS on port 465, STARTTLS when offered, AUTH CRAM-MD5 / LOGIN / PLAIN chosen from what the server advertises.
// The inline SendEmail used by the OTP and invitation mail is NOT changed.
func (m *smtpMailer) SendEmailContext(ctx context.Context, to []string, subject string, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(to) == 0 {
		return errors.New("failed to send email: no recipient")
	}
	for _, recipient := range to {
		parsed, err := mail.ParseAddress(recipient)
		if err != nil || parsed.Address != recipient {
			return errors.New("failed to send email: invalid recipient address")
		}
	}
	if strings.ContainsAny(subject, "\r\n") {
		return errors.New("failed to send email: invalid subject")
	}
	from, err := mail.ParseAddress(m.sender)
	if err != nil {
		return errors.New("failed to send email: invalid sender address")
	}
	if _, err := m.replyToAddress(); err != nil {
		return fmt.Errorf("failed to send email: %w", err)
	}
	plain, _ := ctx.Value(plainTextKey{}).(string)
	msg := m.multipartMessage(to, subject, body, plain)
	if a, ok := ctx.Value(attachmentKey{}).(Attachment); ok {
		if !validAttachment(a) {
			return errors.New("failed to send email: invalid attachment")
		}
		data := a.Data
		msg.Attach(a.Filename, gomail.SetCopyFunc(func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		}), gomail.SetHeader(map[string][]string{"Content-Type": {a.ContentType}}))
	}
	if id, _ := ctx.Value(messageIDKey{}).(string); id != "" {
		domain := "localhost"
		if at := strings.LastIndex(from.Address, "@"); at >= 0 {
			domain = from.Address[at+1:]
		}
		msg.SetHeader("Message-ID", "<"+sanitizeMessageID(id)+"@"+domain+">")
	}

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultSendTimeout)
	}
	if err := m.transmit(ctx, deadline, from.Address, to, msg); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr // the connection was closed because the context ended: report that, not "use of closed connection"
		}
		// The connection deadline is the context deadline, so a network timeout can surface a moment before ctx.Err()
		// does; either way the send ran out of time and the caller is told that. Without a context deadline the
		// default send timeout applies and the real network error is kept.
		var netErr net.Error
		if ok && errors.As(err, &netErr) && netErr.Timeout() {
			return fmt.Errorf("failed to send email: %w", context.DeadlineExceeded)
		}
		return fmt.Errorf("failed to send email: %w", err)
	}
	return nil
}

func (m *smtpMailer) transmit(ctx context.Context, deadline time.Time, from string, to []string, msg *gomail.Message) error {
	addr := net.JoinHostPort(m.host, strconv.Itoa(m.port))
	raw, err := (&net.Dialer{Deadline: deadline}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	// Closing the connection is what interrupts a blocked read/write: the moment the context ends, so does the socket.
	// The callback and the deferred close use the STABLE raw connection (closing it also ends any TLS layer on top);
	// `conn` below may be reassigned to the TLS wrapper and must never be touched from another goroutine.
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	defer raw.Close()
	if err := raw.SetDeadline(deadline); err != nil {
		return err
	}
	conn := raw
	if m.port == 465 { // implicit TLS, like gomail.NewDialer
		tlsConn := tls.Client(raw, &tls.Config{ServerName: m.host})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return err
		}
		conn = tlsConn
	}
	client, err := smtp.NewClient(conn, m.host)
	if err != nil {
		return err
	}
	if err := client.Hello("localhost"); err != nil {
		return err
	}
	if m.port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: m.host}); err != nil {
				return err
			}
		}
	}
	if m.username != "" {
		ok, auths := client.Extension("AUTH")
		if !ok { // fail closed: never fall through to an anonymous send when credentials are configured
			return errors.New("server does not offer AUTH but credentials are configured")
		}
		var auth smtp.Auth
		switch {
		case strings.Contains(auths, "CRAM-MD5"):
			auth = smtp.CRAMMD5Auth(m.username, m.password)
		case strings.Contains(auths, "LOGIN") && !strings.Contains(auths, "PLAIN"):
			auth = &loginAuth{username: m.username, password: m.password, host: m.host}
		default:
			auth = smtp.PlainAuth("", m.username, m.password, m.host)
		}
		if err := client.Auth(auth); err != nil {
			return err
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	for _, recipient := range to {
		if err := client.Rcpt(recipient); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := msg.WriteTo(w); err != nil {
		_ = w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return client.Quit()
}

// sanitizeMessageID keeps only characters that are safe inside a Message-ID local part.
func sanitizeMessageID(id string) string {
	out := make([]rune, 0, len(id))
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
			out = append(out, r)
		}
	}
	return string(out)
}

// loginAuth implements the AUTH LOGIN mechanism that net/smtp does not ship (some providers offer only it).
type loginAuth struct{ username, password, host string }

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalhost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(fromServer))) {
	case "username:":
		return []byte(a.username), nil
	case "password:":
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("unexpected server challenge %q", fromServer)
}

func isLocalhost(name string) bool {
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}
