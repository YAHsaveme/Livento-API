package mailer

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

func TestSendEmailContextAttachesAReceiptPDF(t *testing.T) {
	srv := newRecordingSMTPServer(t)
	defer srv.close()
	m := &smtpMailer{host: srv.host(), port: srv.port(), sender: "Livento <noreply@livento.test>"}
	pdf := []byte("%PDF-1.4 TEST RECEIPT attachment-marker")
	ctx := WithAttachment(WithPlainText(context.Background(), "plain"), Attachment{Filename: "LIVENTO-LVT-RC-2026-000001.pdf", ContentType: "application/pdf", Data: pdf})
	if err := m.SendEmailContext(ctx, []string{"a@example.test"}, "s", "<p>html</p>"); err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	for _, want := range []string{"multipart/mixed", "application/pdf", `filename="LIVENTO-LVT-RC-2026-000001.pdf"`, base64.StdEncoding.EncodeToString(pdf)[:40]} {
		if !strings.Contains(got, want) {
			t.Fatalf("the message lacks %q:\n%s", want, got)
		}
	}
}

func TestSendEmailContextRefusesAnUnsafeAttachment(t *testing.T) {
	m := &smtpMailer{host: "127.0.0.1", port: 1, sender: "noreply@livento.test"}
	for _, a := range []Attachment{
		{Filename: "x\r\nBcc: victim@example.test", ContentType: "application/pdf", Data: []byte("%PDF")},
		{Filename: "../x.pdf", ContentType: "application/pdf", Data: []byte("%PDF")},
		{Filename: "x.exe", ContentType: "application/octet-stream", Data: []byte("MZ")},
		{Filename: "x.pdf", ContentType: "application/pdf"},
	} {
		if err := m.SendEmailContext(WithAttachment(context.Background(), a), []string{"a@example.test"}, "s", "<p>x</p>"); err == nil || !strings.Contains(err.Error(), "invalid attachment") {
			t.Fatalf("%+v: %v", a, err)
		}
	}
}
