package notification

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// TestWritePreviews is a development aid, skipped unless EMAIL_PREVIEW_DIR is set: it writes every queued template
// rendered with sample data as an .html file so the design can be looked at in a browser.
func TestWritePreviews(t *testing.T) {
	dir := os.Getenv("EMAIL_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set EMAIL_PREVIEW_DIR to write the previews")
	}
	logo := os.Getenv("EMAIL_PREVIEW_LOGO") // optional local path replacing the public logo address
	samples := map[string]map[string]any{
		domain.TemplatePaymentReceived: {"plan_name": "Month", "amount_vnd": int64(999000), "order_code": "100000123", "paid_at": "2026-10-18T10:15:00Z"},
		domain.TemplateCreditGranted:   {"credit_minutes": int64(60), "balance_minutes": int64(75), "granted_at": "2026-10-18T10:16:00Z"},
		domain.TemplateBalanceLow:      {"balance_minutes": int64(8), "threshold_minutes": int64(10)},
		domain.TemplateCreditExhausted: {"balance_minutes": int64(0)},
		domain.TemplateSessionEnded:    {"duration_minutes": int64(42), "ended_reason": "Bạn kết thúc phiên", "credit_used_minutes": int64(42), "ended_at": "2026-10-18T11:00:00Z"},
	}
	for template, payload := range samples {
		_, body, _, err := RenderMessage(template, payload)
		if err != nil {
			t.Fatal(err)
		}
		if logo != "" {
			body = strings.ReplaceAll(body, "https://studio.livento.id.vn/email/logo.png", logo)
		}
		if err := os.WriteFile(filepath.Join(dir, template+".html"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
