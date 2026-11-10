package notification

import (
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/emailkit"
)

// everyTemplate is the full set the brief requires. A template added to the code but not here is a
// silent gap, so the count is asserted too.
func everyTemplate() []string {
	return []string{
		domain.TemplatePaymentReceived,
		domain.TemplateCreditGranted,
		domain.TemplateBalanceLow,
		domain.TemplateCreditExhausted,
		domain.TemplateSessionEnded,
	}
}

// The studio link and the do-not-reply line every system email carries (the layout lives in pkg/emailkit).
const (
	brandLink = "https://studio.livento.id.vn/studio"
	footer    = "Đây là email hệ thống tự động, vui lòng không trả lời."
)

func TestRenderProducesEveryRequiredTemplate(t *testing.T) {
	for _, template := range everyTemplate() {
		subject, body, err := Render(template, map[string]any{})
		if err != nil {
			t.Fatalf("%s: %v", template, err)
		}
		if strings.TrimSpace(subject) == "" {
			t.Fatalf("%s: an email must have a subject", template)
		}
		if !strings.Contains(body, brandLink) {
			t.Fatalf("%s: every system email links back to the studio", template)
		}
		if !strings.Contains(body, footer) {
			t.Fatalf("%s: the do-not-reply footer is required", template)
		}
	}
}

// The payload is attacker-influenced (a merchant names their own plan). Nothing from it may become
// markup, in the body or in a header. Each template is given a hostile value in every field it
// actually renders, so the assertion cannot pass by the field being unused.
func TestRenderEscapesEveryPayloadValue(t *testing.T) {
	hostile := `"><script>alert(1)</script>&`
	for _, template := range everyTemplate() {
		payload := map[string]any{}
		for _, key := range payloadKeysOf(template) {
			payload[key] = hostile
		}
		subject, body, err := Render(template, payload)
		if err != nil {
			t.Fatalf("%s: %v", template, err)
		}
		keys := payloadKeysOf(template)
		if len(keys) == 0 {
			// This template renders only formatted numbers, so hostile text has no route into it at
			// all. Assert it is genuinely absent rather than quietly skipping the check.
			if strings.Contains(body, "script") || strings.Contains(body, hostile) {
				t.Fatalf("%s: renders no text field yet echoed the payload:\n%s", template, body)
			}
			continue
		}
		for _, forbidden := range []string{"<script>", "alert(1)</script>", `href=""><script`} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s: payload reached the body unescaped (%q):\n%s", template, forbidden, body)
			}
			if strings.Contains(subject, forbidden) {
				t.Fatalf("%s: payload reached the subject unescaped", template)
			}
		}
		if !strings.Contains(body, "&lt;script&gt;") {
			t.Fatalf("%s: the payload should appear escaped, not vanish:\n%s", template, body)
		}
	}
}

// payloadKeysOf lists the fields a template renders as text, and nil for a template that renders no
// text at all (only formatted numbers). It is the test's own record of the contract: if a template
// starts rendering a new field, this list is where that must be declared.
func payloadKeysOf(template string) []string {
	switch template {
	case domain.TemplatePaymentReceived:
		return []string{"plan_name", "order_code", "paid_at"}
	case domain.TemplateCreditGranted:
		return []string{"granted_at"}
	case domain.TemplateSessionEnded:
		return []string{"session_title", "ended_at"}
	default: // balance_low, credit_exhausted: numbers only
		return nil
	}
}

// A number nobody measured is not zero. Rendering 0 would tell the customer their balance is empty.
func TestRenderUnknownValuesAreNotZero(t *testing.T) {
	subject, body, err := Render(domain.TemplateBalanceLow, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, domain.UnknownValue) {
		t.Fatalf("a missing balance must render as %q:\n%s", domain.UnknownValue, body)
	}
	if strings.Contains(body, "0 phút") || strings.Contains(body, "0 ₫") {
		t.Fatalf("a missing value must never render as zero:\n%s", body)
	}
	if strings.TrimSpace(subject) == "" {
		t.Fatal("the subject must still be usable")
	}
}

// Zero is a real measurement when it was actually recorded, and must be shown as such.
func TestRenderRealZeroIsStillShown(t *testing.T) {
	_, body, err := Render(domain.TemplateCreditExhausted, map[string]any{"balance_minutes": int64(0)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "0 phút") {
		t.Fatalf("a measured zero is a fact, not missing data:\n%s", body)
	}
}

func TestRenderFormatsMoneyAndDuration(t *testing.T) {
	_, body, err := Render(domain.TemplatePaymentReceived, map[string]any{
		"plan_name": "Gói 3 tháng", "amount_vnd": int64(1500000), "order_code": "123456",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "1.500.000 ₫") {
		t.Fatalf("amounts need thousands separators:\n%s", body)
	}
	if !strings.Contains(body, "Gói 3 tháng") {
		t.Fatalf("the plan name is the point of the message:\n%s", body)
	}

	// Key ending in _ms divides by 60,000 to convert to minutes.
	_, body, err = Render(domain.TemplateCreditGranted, map[string]any{"credit_grant_ms": int64(90 * 60000)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "90 phút") {
		t.Fatalf("millisecond value must be divided by 60000 into minutes:\n%s", body)
	}

	// Key ending in _minutes is already in minutes: must not be double-divided down to 0.
	_, body, err = Render(domain.TemplateCreditGranted, map[string]any{"credit_minutes": int64(90)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "90 phút") {
		t.Fatalf("minute value must be shown as 90 phút directly:\n%s", body)
	}
}

func TestRenderRefusesAnUnknownTemplate(t *testing.T) {
	if _, _, err := Render("marketing_blast", map[string]any{}); err == nil {
		t.Fatal("an unknown template must be refused, not silently rendered empty")
	}
}

func TestRenderMessageSubjectsAreBrandedSpecificAndOnOneLine(t *testing.T) {
	cases := []struct {
		template string
		payload  map[string]any
		want     string
	}{
		{domain.TemplatePaymentReceived, map[string]any{"plan_name": "Month"}, "[Livento] Đã nhận thanh toán gói Month"},
		{domain.TemplatePaymentReceived, map[string]any{}, "[Livento] Đã nhận thanh toán"},
		{domain.TemplateCreditGranted, map[string]any{"credit_minutes": int64(60)}, "[Livento] Đã cộng 60 phút vào tài khoản"},
		{domain.TemplateBalanceLow, map[string]any{"balance_minutes": int64(5)}, "[Livento] Phút live sắp hết: còn 5 phút"},
		{domain.TemplateCreditExhausted, map[string]any{}, "[Livento] Đã hết phút live, mua thêm để tiếp tục live"},
		{domain.TemplateSessionEnded, map[string]any{}, "[Livento] Trạng thái phiên đã cập nhật"},
	}
	for _, tc := range cases {
		subject, body, plain, err := RenderMessage(tc.template, tc.payload)
		if err != nil || subject != tc.want {
			t.Errorf("%s: subject %q, want %q (%v)", tc.template, subject, tc.want, err)
		}
		if body == "" || plain == "" || strings.Contains(plain, "<") {
			t.Errorf("%s: HTML and a plain-text alternative are both required", tc.template)
		}
	}
	// a hostile plan name can neither break the subject onto a second line nor run it away
	subject, _, _, _ := RenderMessage(domain.TemplatePaymentReceived, map[string]any{"plan_name": "Month\r\nBcc: evil@example.test " + strings.Repeat("x", 400)})
	if strings.ContainsAny(subject, "\r\n") || len([]rune(subject)) > 120 {
		t.Errorf("subject must stay on one line and short: %q", subject)
	}
}

func TestInquiryMailEscapesVisitorTextAndKeepsTheSubjectOnOneLine(t *testing.T) {
	subject, msg := renderInquiry(domain.Inquiry{
		FullName: "An <script>alert(1)</script>\r\nBcc: evil@example.test", Email: "a@example.test", Phone: "0900", Company: "C", Topic: "T", Message: "<img src=x onerror=alert(1)>",
	})
	html, plain := msg.Render(emailkit.NewBrand(""))
	if strings.ContainsAny(subject, "\r\n") || !strings.HasPrefix(subject, "[Livento] Yêu cầu tư vấn mới") {
		t.Fatalf("subject: %q", subject)
	}
	if strings.Contains(html, "<script>") || strings.Contains(html, "<img src=x") {
		t.Fatalf("visitor text became markup:\n%s", html)
	}
	if !strings.Contains(plain, "Điện thoại: 0900") {
		t.Fatalf("plain text alternative: %q", plain)
	}
}

// The time is Vietnam time written the usual way, with no zone suffix such as "(+07)".
func TestRenderTimesAreVietnamTimeWithoutAZoneSuffix(t *testing.T) {
	_, body, plain, err := RenderMessage(domain.TemplatePaymentReceived, map[string]any{"paid_at": "2026-10-18T10:15:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"html": body, "text": plain} {
		if !strings.Contains(got, "17:15 ngày 18/10/2026") {
			t.Errorf("%s: want 17:15 ngày 18/10/2026", name)
		}
		if strings.Contains(got, "(+07)") || strings.Contains(got, "+07") {
			t.Errorf("%s: no zone suffix expected", name)
		}
	}
}

// The grant email shows the balance of every kind the plan added, and a balance nobody read is unknown, never zero.
func TestCreditGrantedShowsBalancesOfEveryGrantedKind(t *testing.T) {
	subject, body, err := Render(domain.TemplateCreditGranted, map[string]any{
		"credit_grant_ms": int64(60 * 60000), "balance_ms": int64(150 * 60000),
		"photo_units": 20, "photo_balance": int64(35), "video_units": 5, "video_balance": int64(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if subject != "[Livento] Đã cộng 60 phút, 20 lượt ảnh, 5 lượt video vào tài khoản" {
		t.Fatalf("subject: %q", subject)
	}
	for _, want := range []string{"Số dư phút live", "150 phút", "Số dư lượt ảnh", "35", "Số dư lượt video", "Lượt video được cộng"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
	// units-only plan: no minute rows; balance not read: unknown, not 0
	_, body, _ = Render(domain.TemplateCreditGranted, map[string]any{"photo_units": 20})
	if strings.Contains(body, "Phút live được cộng") || !strings.Contains(body, domain.UnknownValue) {
		t.Fatalf("units-only grant with unread balance:\n%s", body)
	}
}
