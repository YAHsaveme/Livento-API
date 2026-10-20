package mailer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

// A template variable must never reach the client unescaped; this is the one place the mailer builds
// a message, so it is where a header or body regression would show up.
func TestMessageCarriesSenderRecipientsSubjectAndHTMLBody(t *testing.T) {
	m := &smtpMailer{sender: "noreply@livento.test"}
	var buf bytes.Buffer
	if _, err := m.message([]string{"a@example.test"}, "Chủ đề", "<p>x</p>").WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"From: noreply@livento.test", "To: a@example.test", "Subject:", "text/html"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("message is missing %q:\n%s", want, buf.String())
		}
	}
}

func TestMessagesSetReplyToOnlyWhenConfigured(t *testing.T) {
	for name, replyTo := range map[string]string{
		"configured": "support@livento.test",
		"unset":      "",
	} {
		t.Run(name, func(t *testing.T) {
			m := &smtpMailer{sender: "noreply@livento.test", replyTo: replyTo}
			var buf bytes.Buffer
			if _, err := m.message([]string{"a@example.test"}, "subject", "<p>body</p>").WriteTo(&buf); err != nil {
				t.Fatal(err)
			}
			parsed, err := mail.ReadMessage(&buf)
			if err != nil {
				t.Fatal(err)
			}
			if got := parsed.Header.Get("Reply-To"); got != replyTo {
				t.Fatalf("Reply-To = %q, want %q", got, replyTo)
			}
		})
	}
}

func TestReplyToRejectsHeaderInjection(t *testing.T) {
	for name, replyTo := range map[string]string{
		"CRLF":        "support@livento.test\r\nBcc: evil@invalid.test",
		"not address": "Support <support@livento.test>",
	} {
		t.Run(name, func(t *testing.T) {
			m := &smtpMailer{host: "127.0.0.1", port: 1, sender: "noreply@livento.test", replyTo: replyTo}
			for sendName, send := range map[string]func() error{
				"HTML": func() error {
					return m.SendEmail([]string{"a@example.test"}, "subject", "body")
				},
				"multipart": func() error {
					return m.SendEmailMultipart([]string{"a@example.test"}, "subject", "<p>body</p>", "body")
				},
				"context": func() error {
					return m.SendEmailContext(context.Background(), []string{"a@example.test"}, "subject", "body")
				},
			} {
				if err := send(); err == nil || !strings.Contains(err.Error(), "invalid reply-to address") {
					t.Fatalf("%s send error = %v, want invalid reply-to address", sendName, err)
				}
			}

			var buf bytes.Buffer
			if _, err := m.message([]string{"a@example.test"}, "subject", "body").WriteTo(&buf); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(buf.String(), "Bcc:") || strings.Contains(buf.String(), "Reply-To:") {
				t.Fatalf("an invalid Reply-To must not reach the message headers:\n%s", buf.String())
			}
		})
	}
}

func TestMultipartMessageWithReplyToIsValid(t *testing.T) {
	m := &smtpMailer{sender: "Livento <noreply@livento.test>", replyTo: "support@livento.test"}
	var buf bytes.Buffer
	if _, err := m.multipartMessage([]string{"a@example.test"}, "subject", "<p>html marker</p>", "plain marker").WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := msg.Header.Get("Reply-To"); got != "support@livento.test" {
		t.Fatalf("Reply-To = %q", got)
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("Content-Type = %q (%v), want multipart/alternative", msg.Header.Get("Content-Type"), err)
	}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	plain, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if got := plain.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("first part Content-Type = %q, want text/plain", got)
	}
	html, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if got := html.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("second part Content-Type = %q, want text/html", got)
	}
	if extra, err := parts.NextPart(); err != io.EOF || extra != nil {
		t.Fatalf("unexpected multipart tail: part=%v err=%v", extra, err)
	}
}

// The deadline is the whole reason SendEmailContext exists: a server that accepts the connection and then never
// answers must not hold the caller, and must not keep our socket either. The assertion runs in its own goroutine
// so a regression fails the test instead of hanging it.
func TestSendEmailContextReturnsAndClosesTheConnectionWhenTheDeadlineExpires(t *testing.T) {
	srv := newBlockingSMTPServer(t)
	defer srv.close()

	m := &smtpMailer{host: srv.host(), port: srv.port(), sender: "noreply@livento.test"}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	returned := make(chan error, 1)
	go func() { returned <- m.SendEmailContext(ctx, []string{"a@example.test"}, "s", "<p>x</p>") }()

	select {
	case err := <-returned:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a send that cannot finish must report the deadline, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the send ignored its deadline: an unresponsive SMTP server still blocks the caller")
	}
	select {
	case <-srv.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the client socket stayed open after the deadline: it would leak a goroutine and a connection per attempt")
	}
}

// A normal exchange: the message reaches the server whole, with a stable Message-ID so a redelivery is recognizable.
func TestSendEmailContextDeliversAndStampsAStableMessageID(t *testing.T) {
	srv := newRecordingSMTPServer(t)
	defer srv.close()
	m := &smtpMailer{host: srv.host(), port: srv.port(), sender: "Livento <noreply@livento.test>"}
	ctx := WithMessageID(context.Background(), "3f2a9c0e-1111-4222-8333-444455556666")
	if err := m.SendEmailContext(ctx, []string{"a@example.test"}, "Chủ đề", "<p>Xin chào</p>"); err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	for _, want := range []string{"MAIL FROM:<noreply@livento.test>", "RCPT TO:<a@example.test>", "Message-ID: <3f2a9c0e-1111-4222-8333-444455556666@livento.test>", "text/html"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the server did not receive %q:\n%s", want, got)
		}
	}
}

// Header injection: a recipient or subject carrying CR/LF never reaches the wire.
func TestSendEmailContextRejectsHeaderInjection(t *testing.T) {
	m := &smtpMailer{host: "127.0.0.1", port: 1, sender: "noreply@livento.test"}
	for name, call := range map[string]func() error{
		"recipient": func() error {
			return m.SendEmailContext(context.Background(), []string{"a@example.test\r\nBcc: evil@example.test"}, "s", "b")
		},
		"subject": func() error {
			return m.SendEmailContext(context.Background(), []string{"a@example.test"}, "s\r\nBcc: evil@example.test", "b")
		},
		"display name recipient": func() error {
			return m.SendEmailContext(context.Background(), []string{"Evil <e@example.test>"}, "s", "b")
		},
	} {
		if err := call(); err == nil || errors.Is(err, context.Canceled) {
			t.Fatalf("%s: injection must be refused before any connection, got %v", name, err)
		}
	}
}

// A cancelled context must never open a connection at all.
func TestSendEmailContextRefusesAnAlreadyCancelledContext(t *testing.T) {
	m := &smtpMailer{host: "127.0.0.1", port: 1, sender: "noreply@livento.test"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.SendEmailContext(ctx, []string{"a@example.test"}, "s", "b"); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// The plain interface stays usable for the three services that send inline.
func TestSMTPMailerCarriesBothInterfaces(t *testing.T) {
	built := NewSMTPMailer("localhost", 1025, "", "", "noreply@livento.test")
	if _, ok := built.(Mailer); !ok {
		t.Fatal("NewSMTPMailer must return a Mailer")
	}
	if _, ok := built.(ContextMailer); !ok {
		t.Fatal("the SMTP mailer must also carry a deadline variant for the queue worker")
	}
}

// blockingSMTPServer answers the greeting and then stops: the SMTP dialogue can never finish. `closed` fires when the
// client closes its end.
type blockingSMTPServer struct {
	ln     net.Listener
	closed chan struct{}
}

func (s *blockingSMTPServer) host() string { return "127.0.0.1" }
func (s *blockingSMTPServer) port() int    { return s.ln.Addr().(*net.TCPAddr).Port }
func (s *blockingSMTPServer) close()       { _ = s.ln.Close() }

func newBlockingSMTPServer(t *testing.T) *blockingSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &blockingSMTPServer{ln: ln, closed: make(chan struct{}, 1)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = conn.Write([]byte("220 blocked.test ESMTP\r\n"))
				_, _ = io.Copy(io.Discard, conn) // never answers; returns only when the client closes the socket
				select {
				case s.closed <- struct{}{}:
				default:
				}
			}()
		}
	}()
	return s
}

// recordingSMTPServer speaks just enough SMTP to accept one message and keeps everything it was sent.
type recordingSMTPServer struct {
	ln   net.Listener
	mu   sync.Mutex
	data strings.Builder
}

func (s *recordingSMTPServer) host() string { return "127.0.0.1" }
func (s *recordingSMTPServer) port() int    { return s.ln.Addr().(*net.TCPAddr).Port }
func (s *recordingSMTPServer) close()       { _ = s.ln.Close() }
func (s *recordingSMTPServer) received() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.String()
}

func newRecordingSMTPServer(t *testing.T) *recordingSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &recordingSMTPServer{ln: ln}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				reply := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
				reply("220 test ESMTP")
				inData := false
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					s.mu.Lock()
					s.data.WriteString(line)
					s.mu.Unlock()
					if inData {
						if strings.TrimRight(line, "\r\n") == "." {
							inData = false
							reply("250 queued")
						}
						continue
					}
					switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
					case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
						reply("250 test")
					case strings.HasPrefix(cmd, "DATA"):
						inData = true
						reply("354 go")
					case strings.HasPrefix(cmd, "QUIT"):
						reply("221 bye")
						return
					default:
						reply("250 ok")
					}
				}
			}()
		}
	}()
	return s
}

// Credentials are configured but the server never offers AUTH (or a STARTTLS-stripping middlebox hid it): refuse
// instead of sending the message anonymously.
func TestSendEmailContextRefusesToSendAnonymouslyWhenCredentialsAreConfigured(t *testing.T) {
	srv := newRecordingSMTPServer(t)
	defer srv.close()

	m := &smtpMailer{host: srv.host(), port: srv.port(), username: "u", password: "p", sender: "noreply@livento.test"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.SendEmailContext(ctx, []string{"a@example.test"}, "s", "<p>x</p>"); err == nil {
		t.Fatal("a send with configured credentials must fail when the server offers no AUTH")
	}
}

// The plain-text alternative travels with the HTML as multipart/alternative, text first, HTML last (the preferred part).
func TestSendEmailContextWithPlainTextIsMultipartAlternative(t *testing.T) {
	srv := newRecordingSMTPServer(t)
	defer srv.close()
	m := &smtpMailer{host: srv.host(), port: srv.port(), sender: "Livento <noreply@livento.test>"}
	ctx := WithPlainText(context.Background(), "plain-alt-marker")
	if err := m.SendEmailContext(ctx, []string{"a@example.test"}, "s", "<p>html-alt-marker</p>"); err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	for _, want := range []string{"multipart/alternative", "text/plain", "text/html", "plain-alt-marker", "html-alt-marker"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the server did not receive %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "text/plain") > strings.Index(got, "text/html") {
		t.Fatalf("the plain part must come before the HTML part:\n%s", got)
	}
}

func TestMultipartMailerIsImplementedBySMTPMailer(t *testing.T) {
	var _ MultipartMailer = &smtpMailer{}
	m := &smtpMailer{sender: "noreply@livento.test"}
	if msg := m.multipartMessage([]string{"a@example.test"}, "s", "<p>x</p>", "  "); msg == nil {
		t.Fatal("an empty text falls back to the HTML-only message")
	}
}

// A display name with non-ASCII letters is encoded on its own; the address stays a plain address.
func TestFromWithANonASCIIDisplayNameKeepsAPlainAddress(t *testing.T) {
	srv := newRecordingSMTPServer(t)
	defer srv.close()
	m := &smtpMailer{host: srv.host(), port: srv.port(), sender: "Livento Việt <noreply@livento.test>"}
	if err := m.SendEmailContext(WithPlainText(context.Background(), "x"), []string{"a@example.test"}, "s", "<p>x</p>"); err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	if !strings.Contains(got, "MAIL FROM:<noreply@livento.test>") || !strings.Contains(got, "<noreply@livento.test>") {
		t.Fatalf("the envelope and the From address must be the plain address:\n%s", got)
	}
	if strings.Contains(got, "Việt <") {
		t.Fatalf("the non-ASCII name must be encoded (RFC 2047), not raw:\n%s", got)
	}
	if !strings.Contains(got, "From: =?UTF-8?") {
		t.Fatalf("the non-ASCII display name must remain RFC 2047 encoded:\n%s", got)
	}
}
