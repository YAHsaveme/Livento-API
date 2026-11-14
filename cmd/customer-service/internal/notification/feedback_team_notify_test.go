package notification_test

import (
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/notification"
)

func TestFeedbackTeamTemplateShowsAndEscapes(t *testing.T) {
	payload := map[string]any{"category": "product", "rating": 4, "message_excerpt": "Góp ý 😊 về sản phẩm",
		"workspace_name": "<script>x</script>\"\r\nBcc: evil@x.vn", "created_at": "2026-11-14T10:00:00Z",
		"allow_follow_up": true, "admin_url": "https://admin.example.vn/feedback"}
	subject, body, _, err := notification.RenderMessage("feedback_team_new", payload)
	if err != nil {
		t.Fatal(err)
	}
	if subject != "[Livento] Góp ý mới" || strings.ContainsAny(subject, "\r\n") {
		t.Fatalf("unsafe subject %q", subject)
	}
	if strings.Contains(body, "<script>") {
		t.Fatal("unsafe body")
	}
	// 10:00Z renders as 17:00 in Vietnam.
	for _, want := range []string{"Sản phẩm", "4/5 sao", "Góp ý 😊 về sản phẩm", "17:00 ngày 14/11/2026", "Có", "https://admin.example.vn/feedback"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
}

func TestFeedbackTeamTemplateOptionalFieldsAndSafety(t *testing.T) {
	// No rating, no consent, unknown category: absent values never turn into 0 or a guessed label.
	subject, body, _, err := notification.RenderMessage("feedback_team_new", map[string]any{"category": "billing",
		"created_at": "2026-11-14T10:00:00Z", "admin_url": "javascript:alert(1)"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Thanh toán", "Không đánh giá sao", "Không", "chưa có dữ liệu"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(body, "javascript:") {
		t.Fatal("non-https link rendered")
	}
	if subject == "" {
		t.Fatal("empty subject")
	}
	// An empty payload must render the unknown markers, never panic.
	if _, body, _, err := notification.RenderMessage("feedback_team_new", map[string]any{}); err != nil || body == "" {
		t.Fatalf("empty payload: %v", err)
	}
}
