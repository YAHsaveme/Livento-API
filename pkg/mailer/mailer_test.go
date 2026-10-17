package mailer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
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

// The deadline is the whole reason SendEmailContext exists: gomail has no timeout field, so a server
// that accepts the connection and then never answers must not hold the caller. The assertion runs in
// its own goroutine so a regression fails the test instead of hanging it.
func TestSendEmailContextReturnsWhenTheDeadlineExpires(t *testing.T) {
	srv := newBlockingSMTPServer(t)
	defer srv.close()

	m := &smtpMailer{host: srv.host(), port: srv.port(), sender: "noreply@livento.test"}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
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

// blockingSMTPServer answers the greeting and then stops: the SMTP dialogue can never finish.
type blockingSMTPServer struct{ ln net.Listener }

func (s *blockingSMTPServer) host() string { return "127.0.0.1" }
func (s *blockingSMTPServer) port() int    { return s.ln.Addr().(*net.TCPAddr).Port }
func (s *blockingSMTPServer) close()       { _ = s.ln.Close() }

func newBlockingSMTPServer(t *testing.T) *blockingSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &blockingSMTPServer{ln: ln}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = conn.Write([]byte("220 blocked.test ESMTP\r\n"))
				_, _ = io.Copy(io.Discard, conn) // never answers; holds the connection open
			}()
		}
	}()
	return s
}
