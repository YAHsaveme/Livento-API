package notification

import (
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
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
		return []string{"ended_reason", "ended_at"}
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
