package emailkit

import (
	"strings"
	"testing"
)

type recordingMailer struct{ html, text, subject string }

func (r *recordingMailer) SendEmail(_ []string, subject, body string) error {
	r.subject, r.html = subject, body
	return nil
}

type multipartRecorder struct{ recordingMailer }

func (r *multipartRecorder) SendEmailMultipart(_ []string, subject, html, text string) error {
	r.subject, r.html, r.text = subject, html, text
	return nil
}

func sample() Message {
	return Message{
		Title:     "Đã nhận thanh toán",
		Preheader: "Gói Month đã được kích hoạt",
		Blocks: []Block{
			Paragraph("Cảm ơn bạn."),
			Facts("Số tiền", "999.000 ₫", "Mã đơn", "123"),
			Code("482913"),
			Callout("Mã hết hạn sau 5 phút."),
		},
		Button: &Button{Label: "Mở Studio", URL: "https://studio.livento.id.vn/studio"},
		Note:   "Nếu không phải bạn, hãy bỏ qua thư này.",
	}
}

func TestRenderHasHTMLAndATextAlternativeWithTheSameFacts(t *testing.T) {
	b := NewBrand("https://studio.livento.id.vn/")
	html, text := sample().Render(b)
	for _, want := range []string{"Đã nhận thanh toán", "999.000 ₫", "482913", "https://studio.livento.id.vn/email/logo.png", "NOVA", "437/14 Hoàng Văn Thụ", "0559 371 255", `href="https://studio.livento.id.vn/studio"`, "Gói Month đã được kích hoạt"} {
		if !strings.Contains(html, want) {
			t.Errorf("html misses %q", want)
		}
	}
	for _, want := range []string{"Đã nhận thanh toán", "Số tiền: 999.000 ₫", "482913", "Mở Studio: https://studio.livento.id.vn/studio", "0559 371 255", "Nếu không phải bạn"} {
		if !strings.Contains(text, want) {
			t.Errorf("text misses %q", want)
		}
	}
	if !strings.Contains(html, "NOVA · Livento") || !strings.Contains(text, "NOVA · Livento") || strings.Contains(html+text, "Dự án") {
		t.Errorf("the footer reads NOVA · Livento, without the word Dự án")
	}
	if strings.Contains(text, "<") || strings.Contains(text, "&nbsp;") {
		t.Errorf("the text alternative must be plain text: %q", text)
	}
}

func TestEveryValueIsEscapedAndOnlyHTTPSButtonsAreDrawn(t *testing.T) {
	evil := `<script>alert(1)</script>"&`
	msg := Message{
		Title:     evil,
		Preheader: evil,
		Blocks:    []Block{Paragraph(evil), Facts(evil, evil), Code(evil), Callout(evil)},
		Button:    &Button{Label: evil, URL: "https://studio.livento.id.vn/x?a=1&b=2"},
		Note:      evil,
	}
	html, _ := msg.Render(NewBrand(""))
	if strings.Contains(html, "<script>") || strings.Contains(html, `alert(1)</script>`) {
		t.Fatalf("untrusted text became markup:\n%s", html)
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Fatal("escaped text expected")
	}
	if !strings.Contains(html, `href="https://studio.livento.id.vn/x?a=1&amp;b=2"`) {
		t.Fatal("the button address is escaped, not rewritten")
	}
	for _, bad := range []string{"javascript:alert(1)", "http://studio.livento.id.vn/x", "data:text/html,x", ""} {
		msg.Button = &Button{Label: "Go", URL: bad}
		h, tx := msg.Render(NewBrand(""))
		if strings.Contains(h, "<a href=") && strings.Contains(h, ">Go</a>") || strings.Contains(tx, "Go:") {
			t.Fatalf("a button must not be drawn for %q", bad)
		}
	}
}

func TestBrandFallsBackToTheStudioWhenTheSiteAddressIsNotHTTPS(t *testing.T) {
	for _, raw := range []string{"", "http://localhost:5173", "javascript:x", "not a url"} {
		if got := NewBrand(raw).WebURL; got != defaultWebURL {
			t.Errorf("%q -> %q", raw, got)
		}
	}
	if got := NewBrand(" https://example.test/ ").WebURL; got != "https://example.test" {
		t.Errorf("trailing slash and spaces trimmed: %q", got)
	}
}

func TestSendUsesMultipartWhenAvailableAndHTMLOtherwise(t *testing.T) {
	b := NewBrand("")
	mp := &multipartRecorder{}
	if err := Send(mp, []string{"a@example.test"}, "[Livento] Thử", sample(), b); err != nil || mp.text == "" || mp.html == "" || mp.subject != "[Livento] Thử" {
		t.Fatalf("multipart path: %+v %v", mp, err)
	}
	plain := &recordingMailer{}
	if err := Send(plain, []string{"a@example.test"}, "s", sample(), b); err != nil || plain.html == "" {
		t.Fatalf("html fallback: %+v %v", plain, err)
	}
}
